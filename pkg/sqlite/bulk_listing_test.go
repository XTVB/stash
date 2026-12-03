//go:build integration
// +build integration

package sqlite_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file are for the methods that read, in one query, what is
// otherwise looked up for one object at a time.

func TestFileStore_FindBaseFilesInPaths(t *testing.T) {
	runWithRollbackTxn(t, "all files, in batches", func(t *testing.T, ctx context.Context) {
		const includeZipContents = true

		all, err := db.File.FindAllInPaths(ctx, nil, includeZipContents, -1, 0)
		require.NoError(t, err)
		require.NotEmpty(t, all)

		byID := make(map[models.FileID]*models.BaseFile)
		for _, f := range all {
			byID[f.Base().ID] = f.Base()
		}

		// read in batches that don't divide evenly into the number of files
		const batchSize = 7
		var got []*models.BaseFile
		var lastID models.FileID
		for {
			batch, err := db.File.FindBaseFilesInPaths(ctx, nil, includeZipContents, lastID, batchSize)
			require.NoError(t, err)

			got = append(got, batch...)
			if len(batch) < batchSize {
				break
			}

			lastID = batch[len(batch)-1].ID
		}

		// every file, once, in order of ID
		require.Len(t, got, len(all))
		assert.True(t, slices.IsSortedFunc(got, func(a, b *models.BaseFile) int { return int(a.ID - b.ID) }))

		for _, f := range got {
			want := byID[f.ID]
			if !assert.NotNil(t, want, "file %d", f.ID) {
				continue
			}

			assert.Equal(t, want.Path, f.Path)
			assert.Equal(t, want.Basename, f.Basename)
			assert.Equal(t, want.ParentFolderID, f.ParentFolderID)
			assert.Equal(t, want.Size, f.Size)
			assert.Equal(t, want.ZipFileID, f.ZipFileID)
			assert.Equal(t, want.MissingSince, f.MissingSince)
			assert.True(t, want.ModTime.Equal(f.ModTime))
		}
	})

	runWithRollbackTxn(t, "file in a zip file", func(t *testing.T, ctx context.Context) {
		inZip := fileIDs[fileIdxInZip]

		files, err := db.File.FindBaseFilesInPaths(ctx, nil, true, inZip-1, 1)
		require.NoError(t, err)
		require.Len(t, files, 1)

		// the zip file is needed to open the file
		f := files[0]
		assert.Equal(t, inZip, f.ID)
		if assert.NotNil(t, f.ZipFileID) && assert.NotNil(t, f.ZipFile) {
			assert.Equal(t, fileIDs[fileIdxZip], *f.ZipFileID)
			assert.Equal(t, fileIDs[fileIdxZip], f.ZipFile.Base().ID)
			assert.Equal(t, getFilePath(folderIdxWithFiles, getFileBaseName(fileIdxZip)), f.ZipFile.Base().Path)
		}

		// and is left out along with the contents of zip files
		files, err = db.File.FindBaseFilesInPaths(ctx, nil, false, 0, 100000)
		require.NoError(t, err)
		for _, f := range files {
			assert.NotEqual(t, inZip, f.ID)
			assert.Nil(t, f.ZipFileID)
		}
	})

	runWithRollbackTxn(t, "in a path", func(t *testing.T, ctx context.Context) {
		files, err := db.File.FindBaseFilesInPaths(ctx, []string{folderPaths[folderIdxWithSceneFiles]}, true, 0, 100000)
		require.NoError(t, err)

		var got []models.FileID
		for _, f := range files {
			got = append(got, f.ID)
		}

		assert.ElementsMatch(t, sceneFileIDs, got)
	})

	runWithRollbackTxn(t, "marked as missing", func(t *testing.T, ctx context.Context) {
		id := sceneFileIDs[0]

		missingSince := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		require.NoError(t, db.File.SetMissing(ctx, id, &missingSince))

		files, err := db.File.FindBaseFilesInPaths(ctx, nil, true, id-1, 1)
		require.NoError(t, err)
		require.Len(t, files, 1)
		assert.NotNil(t, files[0].MissingSince)
	})
}

func TestFileStore_GetFileAssociations(t *testing.T) {
	runWithRollbackTxn(t, "", func(t *testing.T, ctx context.Context) {
		other := fileIDs[fileIdxZip]

		ids := []models.FileID{other}
		ids = append(ids, sceneFileIDs...)
		ids = append(ids, imageFileIDs...)

		got, err := db.File.GetFileAssociations(ctx, ids)
		require.NoError(t, err)

		assert.Equal(t, fileIDSet(sceneFileIDs), got.SceneFiles)
		assert.Equal(t, fileIDSet(imageFileIDs), got.ImageFiles)
		// the gallery files were not asked about
		assert.Empty(t, got.GalleryFiles)

		got, err = db.File.GetFileAssociations(ctx, []models.FileID{other})
		require.NoError(t, err)
		assert.Empty(t, got.SceneFiles)
		assert.Empty(t, got.ImageFiles)
		assert.Empty(t, got.GalleryFiles)

		got, err = db.File.GetFileAssociations(ctx, nil)
		require.NoError(t, err)
		assert.Empty(t, got.SceneFiles)
		assert.Empty(t, got.ImageFiles)
		assert.Empty(t, got.GalleryFiles)
	})
}

func TestSceneStore_AllFingerprints(t *testing.T) {
	runWithRollbackTxn(t, "", func(t *testing.T, ctx context.Context) {
		oshashes, err := db.Scene.AllFingerprints(ctx, models.FingerprintTypeOshash)
		require.NoError(t, err)

		checksums, err := db.Scene.AllFingerprints(ctx, models.FingerprintTypeMD5)
		require.NoError(t, err)

		// the fingerprints of every scene file
		for i := range sceneFileIDs {
			assert.Contains(t, oshashes, getSceneStringValue(i, "oshash"))
			assert.Contains(t, checksums, getSceneStringValue(i, checksumField))
		}

		// by type
		assert.NotContains(t, oshashes, getSceneStringValue(0, checksumField))
		// and not those of other files
		assert.NotContains(t, checksums, getImageStringValue(0, checksumField))
		assert.NotContains(t, oshashes, getPrefixedStringValue("file", fileIdxZip, "oshash"))

		// a scene that is destroyed no longer has any
		require.NoError(t, db.Scene.Destroy(ctx, sceneIDs[sceneIdxWithGallery]))

		oshashes, err = db.Scene.AllFingerprints(ctx, models.FingerprintTypeOshash)
		require.NoError(t, err)
		assert.NotContains(t, oshashes, getSceneStringValue(sceneIdxWithGallery, "oshash"))
	})
}

func TestImageStore_AllFingerprints(t *testing.T) {
	runWithRollbackTxn(t, "", func(t *testing.T, ctx context.Context) {
		checksums, err := db.Image.AllFingerprints(ctx, models.FingerprintTypeMD5)
		require.NoError(t, err)

		for i := range imageFileIDs {
			assert.Contains(t, checksums, getImageStringValue(i, checksumField))
		}

		assert.NotContains(t, checksums, getSceneStringValue(0, checksumField))

		oshashes, err := db.Image.AllFingerprints(ctx, models.FingerprintTypeOshash)
		require.NoError(t, err)
		assert.Empty(t, oshashes)

		require.NoError(t, db.Image.Destroy(ctx, imageIDs[imageIdxWithGallery]))

		checksums, err = db.Image.AllFingerprints(ctx, models.FingerprintTypeMD5)
		require.NoError(t, err)
		assert.NotContains(t, checksums, getImageStringValue(imageIdxWithGallery, checksumField))
	})
}

func TestSceneMarkerStore_AllSecondsBySceneFingerprint(t *testing.T) {
	runWithRollbackTxn(t, "", func(t *testing.T, ctx context.Context) {
		// the scenes that the test data has markers for, which are all at
		// the start of the scene
		want := make(map[string]map[int]struct{})
		for _, spec := range markerSpecs {
			want[getSceneStringValue(spec.sceneIdx, "oshash")] = map[int]struct{}{0: {}}
		}
		require.NotEmpty(t, want)
		require.NotContains(t, want, getSceneStringValue(sceneIdxWithGallery, "oshash"))

		got, err := db.SceneMarker.AllSecondsBySceneFingerprint(ctx, models.FingerprintTypeOshash)
		require.NoError(t, err)
		assert.Equal(t, want, got)

		// the time of a marker is in whole seconds
		marker := models.SceneMarker{
			Title:        "marker",
			Seconds:      12.7,
			PrimaryTagID: tagIDs[tagIdxWithPrimaryMarkers],
			SceneID:      sceneIDs[sceneIdxWithGallery],
		}
		require.NoError(t, db.SceneMarker.Create(ctx, &marker))

		want[getSceneStringValue(sceneIdxWithGallery, "oshash")] = map[int]struct{}{12: {}}

		got, err = db.SceneMarker.AllSecondsBySceneFingerprint(ctx, models.FingerprintTypeOshash)
		require.NoError(t, err)
		assert.Equal(t, want, got)

		// by the type of fingerprint
		got, err = db.SceneMarker.AllSecondsBySceneFingerprint(ctx, models.FingerprintTypeMD5)
		require.NoError(t, err)
		assert.Contains(t, got, getSceneStringValue(sceneIdxWithMarkers, checksumField))
		assert.NotContains(t, got, getSceneStringValue(sceneIdxWithMarkers, "oshash"))
	})
}

func TestBlobStore_AllChecksums(t *testing.T) {
	runWithRollbackTxn(t, "", func(t *testing.T, ctx context.Context) {
		before, err := db.Blobs.AllChecksums(ctx)
		require.NoError(t, err)

		checksum, err := db.Blobs.Write(ctx, []byte("a blob that no other test writes"))
		require.NoError(t, err)
		require.NotContains(t, before, checksum)

		after, err := db.Blobs.AllChecksums(ctx)
		require.NoError(t, err)

		assert.Contains(t, after, checksum)
		assert.Len(t, after, len(before)+1)
	})
}

func TestGalleryStore_AllGeneratedCoverIDs(t *testing.T) {
	runWithRollbackTxn(t, "", func(t *testing.T, ctx context.Context) {
		// none of the galleries in the test data has a generated cover
		got, err := db.Gallery.AllGeneratedCoverIDs(ctx)
		require.NoError(t, err)
		assert.Empty(t, got)

		withCover := []int{galleryIDs[galleryIdxWithScene], galleryIDs[galleryIdxWithImage]}
		for _, id := range withCover {
			require.NoError(t, db.Gallery.SetHasGeneratedCover(ctx, id, true))
		}

		got, err = db.Gallery.AllGeneratedCoverIDs(ctx)
		require.NoError(t, err)
		assert.ElementsMatch(t, withCover, got)

		// once a cover is reset, or its gallery is destroyed
		require.NoError(t, db.Gallery.SetHasGeneratedCover(ctx, withCover[0], false))
		require.NoError(t, db.Gallery.Destroy(ctx, withCover[1]))

		got, err = db.Gallery.AllGeneratedCoverIDs(ctx)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}
