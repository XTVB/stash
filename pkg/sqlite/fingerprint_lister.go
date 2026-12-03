package sqlite

import (
	"context"
	"fmt"

	"github.com/stashapp/stash/pkg/models"
)

// the stores are asked for these by type assertion, so check here that they
// still provide them
var (
	_ models.ObjectFingerprintLister     = (*SceneStore)(nil)
	_ models.ObjectFingerprintLister     = (*ImageStore)(nil)
	_ models.SceneMarkerSecondsLister    = (*SceneMarkerStore)(nil)
	_ models.BlobChecksumLister          = (*BlobStore)(nil)
	_ models.GalleryGeneratedCoverLister = (*GalleryStore)(nil)
)

// allStrings returns the distinct values of the single column that the query
// selects.
func allStrings(ctx context.Context, query string, args ...interface{}) (map[string]struct{}, error) {
	// a bounded read of a single column. A cancellable context makes the
	// database driver start a goroutine for every row.
	rows, err := dbWrapper.Queryx(context.WithoutCancel(ctx), query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ret := make(map[string]struct{})
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}

		ret[v] = struct{}{}
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return ret, nil
}

// allObjectFingerprints returns the fingerprints of the given type of every
// file of a kind of object. filesJoinTable is the table that joins the
// objects to their files: every row of it is for an object that exists, so
// the table of the objects isn't read.
func allObjectFingerprints(ctx context.Context, filesJoinTable string, fingerprintType string) (map[string]struct{}, error) {
	query := fmt.Sprintf(`SELECT ff.fingerprint FROM %[1]s ff
INNER JOIN %[2]s jf ON jf.file_id = ff.file_id
WHERE ff.type = ?`, fingerprintTable, filesJoinTable)

	ret, err := allStrings(ctx, query, fingerprintType)
	if err != nil {
		return nil, fmt.Errorf("getting %s fingerprints of %s: %w", fingerprintType, filesJoinTable, err)
	}

	return ret, nil
}

// AllFingerprints returns the fingerprints of the given type of every file
// that is associated with a scene.
func (qb *SceneStore) AllFingerprints(ctx context.Context, fingerprintType string) (map[string]struct{}, error) {
	return allObjectFingerprints(ctx, scenesFilesTable, fingerprintType)
}

// AllFingerprints returns the fingerprints of the given type of every file
// that is associated with an image.
func (qb *ImageStore) AllFingerprints(ctx context.Context, fingerprintType string) (map[string]struct{}, error) {
	return allObjectFingerprints(ctx, imagesFilesTable, fingerprintType)
}

// AllSecondsBySceneFingerprint returns the time of every marker, in whole
// seconds, by each fingerprint of the given type of the files of the scene
// that the marker is in.
func (qb *SceneMarkerStore) AllSecondsBySceneFingerprint(ctx context.Context, fingerprintType string) (map[string]map[int]struct{}, error) {
	query := fmt.Sprintf(`SELECT ff.fingerprint, sm.seconds FROM %s sm
INNER JOIN %s sf ON sf.scene_id = sm.scene_id
INNER JOIN %s ff ON ff.file_id = sf.file_id
WHERE ff.type = ?`, sceneMarkerTable, scenesFilesTable, fingerprintTable)

	rows, err := dbWrapper.Queryx(context.WithoutCancel(ctx), query, fingerprintType)
	if err != nil {
		return nil, fmt.Errorf("getting scene marker times: %w", err)
	}
	defer rows.Close()

	ret := make(map[string]map[int]struct{})
	for rows.Next() {
		var (
			fingerprint string
			seconds     float64
		)

		if err := rows.Scan(&fingerprint, &seconds); err != nil {
			return nil, fmt.Errorf("getting scene marker times: %w", err)
		}

		if ret[fingerprint] == nil {
			ret[fingerprint] = make(map[int]struct{})
		}

		// generated files for a marker are named for its whole seconds
		ret[fingerprint][int(seconds)] = struct{}{}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("getting scene marker times: %w", err)
	}

	return ret, nil
}

// AllChecksums returns the checksum of every blob entry.
func (qb *BlobStore) AllChecksums(ctx context.Context) (map[string]struct{}, error) {
	ret, err := allStrings(ctx, fmt.Sprintf("SELECT checksum FROM %s", blobTable))
	if err != nil {
		return nil, fmt.Errorf("getting blob checksums: %w", err)
	}

	return ret, nil
}

// AllGeneratedCoverIDs returns the ID of every gallery that has a generated
// cover.
func (qb *GalleryStore) AllGeneratedCoverIDs(ctx context.Context) ([]int, error) {
	query := fmt.Sprintf("SELECT id FROM %s WHERE has_generated_cover = 1", galleryTable)

	var ret []int
	if err := querySelect(context.WithoutCancel(ctx), query, nil, &ret); err != nil {
		return nil, fmt.Errorf("getting galleries with generated covers: %w", err)
	}

	return ret, nil
}
