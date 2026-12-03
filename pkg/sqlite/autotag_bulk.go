package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stashapp/stash/pkg/models"
)

// autoTagBulkStore implements models.AutoTagBulkReaderWriter for the scene,
// image and gallery stores, which differ only in the names of their tables.
type autoTagBulkStore struct {
	// table is the table of the objects
	table string
	// filesTable is the table that joins the objects to their files, and
	// objectIDColumn the column in the join tables for the ID of the object
	filesTable     string
	objectIDColumn string

	performersTable string
	tagsTable       string

	// lockedFieldsTable is the table of the locked fields of the objects. It
	// is empty if they don't have lockable fields.
	lockedFieldsTable string

	// folderBased is true if the objects may be based on a folder instead
	// of a file, and have a title, as galleries do
	folderBased bool
}

// the stores are asked for this by type assertion, so check here that they
// still provide it
var (
	_ models.AutoTagBulkReaderWriter = (*SceneStore)(nil)
	_ models.AutoTagBulkReaderWriter = (*ImageStore)(nil)
	_ models.AutoTagBulkReaderWriter = (*GalleryStore)(nil)
)

var (
	sceneAutoTagBulkStore = autoTagBulkStore{
		table:           sceneTable,
		filesTable:      scenesFilesTable,
		objectIDColumn:  sceneIDColumn,
		performersTable: performersScenesTable,
		tagsTable:       scenesTagsTable,

		lockedFieldsTable: scenesLockedFieldsTable,
	}

	imageAutoTagBulkStore = autoTagBulkStore{
		table:           imageTable,
		filesTable:      imagesFilesTable,
		objectIDColumn:  imageIDColumn,
		performersTable: performersImagesTable,
		tagsTable:       imagesTagsTable,
	}

	galleryAutoTagBulkStore = autoTagBulkStore{
		table:           galleryTable,
		filesTable:      galleriesFilesTable,
		objectIDColumn:  galleryIDColumn,
		performersTable: performersGalleriesTable,
		tagsTable:       galleriesTagsTable,
		folderBased:     true,
	}
)

func (qb *SceneStore) FindAutoTagSubjects(ctx context.Context, ids []int, options models.AutoTagSubjectOptions) ([]*models.AutoTagSubject, error) {
	return sceneAutoTagBulkStore.findSubjects(ctx, ids, options)
}

func (qb *SceneStore) ApplyAutoTagUpdates(ctx context.Context, updates []models.AutoTagUpdate) error {
	return sceneAutoTagBulkStore.applyUpdates(ctx, updates)
}

func (qb *ImageStore) FindAutoTagSubjects(ctx context.Context, ids []int, options models.AutoTagSubjectOptions) ([]*models.AutoTagSubject, error) {
	return imageAutoTagBulkStore.findSubjects(ctx, ids, options)
}

func (qb *ImageStore) ApplyAutoTagUpdates(ctx context.Context, updates []models.AutoTagUpdate) error {
	return imageAutoTagBulkStore.applyUpdates(ctx, updates)
}

func (qb *GalleryStore) FindAutoTagSubjects(ctx context.Context, ids []int, options models.AutoTagSubjectOptions) ([]*models.AutoTagSubject, error) {
	return galleryAutoTagBulkStore.findSubjects(ctx, ids, options)
}

func (qb *GalleryStore) ApplyAutoTagUpdates(ctx context.Context, updates []models.AutoTagUpdate) error {
	return galleryAutoTagBulkStore.applyUpdates(ctx, updates)
}

// idList returns the IDs as a comma separated list, for use in an IN clause.
// The IDs are written into the query rather than bound, since there can be
// more of them than the number of parameters that a statement can have.
func idList(ids []int) string {
	var sb strings.Builder
	sb.Grow(len(ids) * 8)

	for i, id := range ids {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.Itoa(id))
	}

	return sb.String()
}

func (s *autoTagBulkStore) findSubjects(ctx context.Context, ids []int, options models.AutoTagSubjectOptions) ([]*models.AutoTagSubject, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	// these are bounded reads of a batch of rows. A cancellable context
	// makes the database driver start a goroutine for every row.
	ctx = context.WithoutCancel(ctx)

	in := idList(ids)
	byID := make(map[int]*models.AutoTagSubject, len(ids))

	// the path is that of the primary file, as it is for the Path field of
	// the object
	columns := "o.id, o.studio_id IS NOT NULL, folders.path, files.basename"
	joins := fmt.Sprintf(` LEFT JOIN %[1]s jf ON jf.%[2]s = o.id AND jf."primary" = 1
LEFT JOIN files ON files.id = jf.file_id
LEFT JOIN folders ON folders.id = files.parent_folder_id`, s.filesTable, s.objectIDColumn)

	if s.folderBased {
		columns += ", object_folder.path, o.title"
		joins += " LEFT JOIN folders object_folder ON object_folder.id = o.folder_id"
	}

	query := fmt.Sprintf("SELECT %s FROM %s o%s WHERE o.id IN (%s)", columns, s.table, joins, in)

	rows, err := dbWrapper.Queryx(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("finding %s for auto-tag: %w", s.table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			subject    models.AutoTagSubject
			fileFolder sql.NullString
			basename   sql.NullString
			folder     sql.NullString
			title      sql.NullString
		)

		dest := []interface{}{&subject.ID, &subject.HasStudio, &fileFolder, &basename}
		if s.folderBased {
			dest = append(dest, &folder, &title)
		}

		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("finding %s for auto-tag: %w", s.table, err)
		}

		switch {
		case fileFolder.Valid && basename.Valid:
			subject.Path = filepath.Join(fileFolder.String, basename.String)
			subject.FileBased = true
		case folder.Valid:
			subject.Path = folder.String
		}

		switch {
		case subject.Path != "":
			subject.DisplayName = subject.Path
		case title.String != "":
			subject.DisplayName = title.String
		default:
			subject.DisplayName = strconv.Itoa(subject.ID)
		}

		byID[subject.ID] = &subject
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("finding %s for auto-tag: %w", s.table, err)
	}

	if options.PerformerIDs {
		if err := s.loadRelatedIDs(ctx, s.performersTable, performerIDColumn, in, func(subject *models.AutoTagSubject, id int) {
			subject.PerformerIDs = append(subject.PerformerIDs, id)
		}, byID); err != nil {
			return nil, err
		}
	}

	if options.TagIDs {
		if err := s.loadRelatedIDs(ctx, s.tagsTable, tagIDColumn, in, func(subject *models.AutoTagSubject, id int) {
			subject.TagIDs = append(subject.TagIDs, id)
		}, byID); err != nil {
			return nil, err
		}
	}

	if s.lockedFieldsTable != "" {
		if err := s.loadLockedFields(ctx, in, byID); err != nil {
			return nil, err
		}
	}

	ret := make([]*models.AutoTagSubject, 0, len(byID))
	for _, id := range ids {
		if subject := byID[id]; subject != nil {
			ret = append(ret, subject)
		}
	}

	return ret, nil
}

func (s *autoTagBulkStore) loadRelatedIDs(ctx context.Context, joinTable string, relatedIDColumn string, in string, add func(subject *models.AutoTagSubject, id int), byID map[int]*models.AutoTagSubject) error {
	query := fmt.Sprintf("SELECT %[1]s, %[2]s FROM %[3]s WHERE %[1]s IN (%[4]s)", s.objectIDColumn, relatedIDColumn, joinTable, in)

	rows, err := dbWrapper.Queryx(ctx, query)
	if err != nil {
		return fmt.Errorf("finding %s for auto-tag: %w", joinTable, err)
	}
	defer rows.Close()

	for rows.Next() {
		var objectID, relatedID int
		if err := rows.Scan(&objectID, &relatedID); err != nil {
			return fmt.Errorf("finding %s for auto-tag: %w", joinTable, err)
		}

		if subject := byID[objectID]; subject != nil {
			add(subject, relatedID)
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("finding %s for auto-tag: %w", joinTable, err)
	}

	return nil
}

func (s *autoTagBulkStore) loadLockedFields(ctx context.Context, in string, byID map[int]*models.AutoTagSubject) error {
	query := fmt.Sprintf("SELECT %[1]s, %[2]s FROM %[3]s WHERE %[1]s IN (%[4]s)", s.objectIDColumn, sceneLockedFieldColumn, s.lockedFieldsTable, in)

	rows, err := dbWrapper.Queryx(ctx, query)
	if err != nil {
		return fmt.Errorf("finding %s for auto-tag: %w", s.lockedFieldsTable, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			objectID int
			field    string
		)
		if err := rows.Scan(&objectID, &field); err != nil {
			return fmt.Errorf("finding %s for auto-tag: %w", s.lockedFieldsTable, err)
		}

		subject := byID[objectID]
		if subject == nil {
			continue
		}

		switch models.SceneLockableField(field) {
		case models.SceneLockableFieldPerformers:
			subject.PerformersLocked = true
		case models.SceneLockableFieldStudio:
			subject.StudioLocked = true
		case models.SceneLockableFieldTags:
			subject.TagsLocked = true
		}
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("finding %s for auto-tag: %w", s.lockedFieldsTable, err)
	}

	return nil
}

func (s *autoTagBulkStore) applyUpdates(ctx context.Context, updates []models.AutoTagUpdate) error {
	if len(updates) == 0 {
		return nil
	}

	// as findSubjects: these are the writes for a batch of objects, and a
	// cancellable context makes the database driver start a goroutine for
	// every statement that is executed
	ctx = context.WithoutCancel(ctx)

	// as UpdatePartial does when adding to a relationship, ignore what is
	// already there
	insertQuery := func(joinTable string, relatedIDColumn string) string {
		return fmt.Sprintf("INSERT INTO %[1]s (%[2]s, %[3]s) VALUES (?, ?) ON CONFLICT (%[2]s, %[3]s) DO NOTHING", joinTable, s.objectIDColumn, relatedIDColumn)
	}

	// the statements are prepared when first needed, then reused for every
	// update
	var stmts []*stmt
	defer func() {
		for _, st := range stmts {
			_ = st.Close()
		}
	}()

	prepare := func(dst **stmt, query string) (*stmt, error) {
		if *dst == nil {
			st, err := dbWrapper.Prepare(ctx, query)
			if err != nil {
				return nil, err
			}

			*dst = st
			stmts = append(stmts, st)
		}

		return *dst, nil
	}

	var performerStmt, tagStmt, studioStmt, touchStmt *stmt

	// every update made to an object sets its updated_at, as UpdatePartial
	// does
	updatedAt := Timestamp{Timestamp: time.Now()}

	for _, u := range updates {
		touch := false

		if len(u.PerformerIDs) > 0 {
			st, err := prepare(&performerStmt, insertQuery(s.performersTable, performerIDColumn))
			if err != nil {
				return err
			}

			for _, id := range u.PerformerIDs {
				if _, err := dbWrapper.ExecStmt(ctx, st, u.ID, id); err != nil {
					return fmt.Errorf("adding performer %d to %s %d: %w", id, s.table, u.ID, err)
				}
			}

			touch = true
		}

		if u.StudioID != nil {
			// don't set if already set
			st, err := prepare(&studioStmt, fmt.Sprintf("UPDATE %s SET %s = ?, updated_at = ? WHERE id = ? AND %[2]s IS NULL", s.table, studioIDColumn))
			if err != nil {
				return err
			}

			if _, err := dbWrapper.ExecStmt(ctx, st, *u.StudioID, updatedAt, u.ID); err != nil {
				return fmt.Errorf("setting studio %d on %s %d: %w", *u.StudioID, s.table, u.ID, err)
			}
		}

		if len(u.TagIDs) > 0 {
			st, err := prepare(&tagStmt, insertQuery(s.tagsTable, tagIDColumn))
			if err != nil {
				return err
			}

			for _, id := range u.TagIDs {
				if _, err := dbWrapper.ExecStmt(ctx, st, u.ID, id); err != nil {
					return fmt.Errorf("adding tag %d to %s %d: %w", id, s.table, u.ID, err)
				}
			}

			touch = true
		}

		if touch {
			st, err := prepare(&touchStmt, fmt.Sprintf("UPDATE %s SET updated_at = ? WHERE id = ?", s.table))
			if err != nil {
				return err
			}

			if _, err := dbWrapper.ExecStmt(ctx, st, updatedAt, u.ID); err != nil {
				return fmt.Errorf("updating %s %d: %w", s.table, u.ID, err)
			}
		}
	}

	return nil
}
