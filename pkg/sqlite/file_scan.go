package sqlite

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/models"
	"gopkg.in/guregu/null.v4"
)

// the file store is asked for these by type assertion, so check here that it
// still provides them
var (
	_ models.FolderFileAssociationGetter = (*FileStore)(nil)
	_ models.FileAssociationGetter       = (*FileStore)(nil)
	_ file.BaseFileFinder                = (*FileStore)(nil)
)

// fileAssociationsQuery selects, for each file, whether it has a scene, an
// image and a gallery associated with it.
const fileAssociationsQuery = `SELECT f.id,
	EXISTS(SELECT 1 FROM ` + scenesFilesTable + ` WHERE file_id = f.id),
	EXISTS(SELECT 1 FROM ` + imagesFilesTable + ` WHERE file_id = f.id),
	EXISTS(SELECT 1 FROM ` + galleriesFilesTable + ` WHERE file_id = f.id)
FROM ` + fileTable + ` f WHERE `

func queryFileAssociations(ctx context.Context, where string, args ...interface{}) (*models.FolderFileAssociations, error) {
	ret := &models.FolderFileAssociations{
		SceneFiles:   make(map[models.FileID]struct{}),
		ImageFiles:   make(map[models.FileID]struct{}),
		GalleryFiles: make(map[models.FileID]struct{}),
	}

	rows, err := dbWrapper.Queryx(ctx, fileAssociationsQuery+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id                    models.FileID
			scene, image, gallery bool
		)

		if err := rows.Scan(&id, &scene, &image, &gallery); err != nil {
			return nil, err
		}

		if scene {
			ret.SceneFiles[id] = struct{}{}
		}
		if image {
			ret.ImageFiles[id] = struct{}{}
		}
		if gallery {
			ret.GalleryFiles[id] = struct{}{}
		}
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return ret, nil
}

// GetFolderFileAssociations returns which of the files directly within the
// folder have scenes, images or galleries associated with them, and whether
// the folder itself has a gallery.
func (qb *FileStore) GetFolderFileAssociations(ctx context.Context, folderID models.FolderID) (*models.FolderFileAssociations, error) {
	const galleryQuery = `SELECT EXISTS(SELECT 1 FROM ` + galleryTable + ` WHERE folder_id = ?)`

	ret, err := queryFileAssociations(ctx, "f.parent_folder_id = ?", folderID)
	if err != nil {
		return nil, fmt.Errorf("getting file associations for folder %d: %w", folderID, err)
	}

	if err := dbWrapper.Get(ctx, &ret.HasFolderGallery, galleryQuery, folderID); err != nil {
		return nil, fmt.Errorf("getting gallery for folder %d: %w", folderID, err)
	}

	return ret, nil
}

// GetFileAssociations returns which of the files with the given IDs have
// scenes, images or galleries associated with them.
func (qb *FileStore) GetFileAssociations(ctx context.Context, fileIDs []models.FileID) (*models.FolderFileAssociations, error) {
	if len(fileIDs) == 0 {
		return queryFileAssociations(ctx, "0")
	}

	ids := make([]int, len(fileIDs))
	for i, id := range fileIDs {
		ids[i] = int(id)
	}

	ret, err := queryFileAssociations(ctx, "f.id IN ("+idList(ids)+")")
	if err != nil {
		return nil, fmt.Errorf("getting file associations: %w", err)
	}

	return ret, nil
}

// FindBaseFilesInPaths returns the files that are within any of the given
// paths, or all files if p is empty, in order of their IDs. It returns up to
// limit files with IDs greater than afterID, so that all of the files can be
// read in batches by passing the ID of the last file of each batch.
//
// Only what is common to all files is returned: the fingerprints, and the
// details of video and image files, are not loaded. This makes it much
// cheaper than FindAllInPaths where only the paths of the files are needed.
func (qb *FileStore) FindBaseFilesInPaths(ctx context.Context, p []string, includeZipContents bool, afterID models.FileID, limit int) ([]*models.BaseFile, error) {
	query := `SELECT f.id, f.basename, f.zip_file_id, f.parent_folder_id, f.size, f.mod_time, f.missing_since, f.created_at, f.updated_at,
	folders.path, zip_files.basename, zip_folders.path, zip_files.size
FROM ` + fileTable + ` f
INNER JOIN ` + folderTable + ` folders ON f.parent_folder_id = folders.id
LEFT JOIN ` + fileTable + ` zip_files ON f.zip_file_id = zip_files.id
LEFT JOIN ` + folderTable + ` zip_folders ON zip_files.parent_folder_id = zip_folders.id
WHERE f.id > ?`

	args := []interface{}{afterID}

	if len(p) > 0 {
		// as allInPaths
		query += " AND ("
		for i, pp := range p {
			if i > 0 {
				query += " OR "
			}
			query += "folders.path = ? OR folders.path LIKE ?"
			args = append(args, pp, pp+string(filepath.Separator)+"%")
		}
		query += ")"
	}

	if !includeZipContents {
		query += " AND f.zip_file_id IS NULL"
	}

	query += " ORDER BY f.id LIMIT ?"
	args = append(args, limit)

	rows, err := dbWrapper.Queryx(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("getting files by path %s: %w", p, err)
	}
	defer rows.Close()

	var ret []*models.BaseFile
	for rows.Next() {
		var (
			f             models.BaseFile
			zipFileID     null.Int
			modTime       NullTimestamp
			missingSince  NullTimestamp
			createdAt     NullTimestamp
			updatedAt     NullTimestamp
			folderPath    string
			zipBasename   null.String
			zipFolderPath null.String
			zipSize       null.Int
		)

		if err := rows.Scan(&f.ID, &f.Basename, &zipFileID, &f.ParentFolderID, &f.Size, &modTime, &missingSince, &createdAt, &updatedAt,
			&folderPath, &zipBasename, &zipFolderPath, &zipSize); err != nil {
			return nil, fmt.Errorf("getting files by path %s: %w", p, err)
		}

		// as fileQueryRow.resolve
		f.Path = filepath.Join(folderPath, f.Basename)
		f.ZipFileID = nullIntFileIDPtr(zipFileID)
		f.ModTime = modTime.Timestamp
		f.MissingSince = missingSince.TimePtr()
		f.CreatedAt = createdAt.Timestamp
		f.UpdatedAt = updatedAt.Timestamp

		if f.ZipFileID != nil && zipFolderPath.Valid && zipBasename.Valid {
			f.ZipFile = &models.BaseFile{
				ID:       *f.ZipFileID,
				Path:     filepath.Join(zipFolderPath.String, zipBasename.String),
				Basename: zipBasename.String,
				Size:     zipSize.Int64,
			}
		}

		ret = append(ret, &f)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("getting files by path %s: %w", p, err)
	}

	return ret, nil
}
