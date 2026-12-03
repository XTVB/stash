//go:build integration
// +build integration

package sqlite_test

import (
	"context"
	"testing"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fileIDSet returns the set of the IDs, leaving out the zero ID that the test
// data uses for an object that has no file.
func fileIDSet(ids []models.FileID) map[models.FileID]struct{} {
	ret := make(map[models.FileID]struct{})
	for _, id := range ids {
		if id != 0 {
			ret[id] = struct{}{}
		}
	}
	return ret
}

// TestFileStore_GetFolderFileAssociations checks the associations of the
// files in each of the folders that the test data has files in: every scene,
// image and gallery file is associated with a scene, image or gallery, and
// the other files are associated with nothing.
func TestFileStore_GetFolderFileAssociations(t *testing.T) {
	none := map[models.FileID]struct{}{}

	for _, tc := range []struct {
		name      string
		folderIdx int

		scenes, images, galleries map[models.FileID]struct{}
	}{
		{name: "scene files", folderIdx: folderIdxWithSceneFiles, scenes: fileIDSet(sceneFileIDs), images: none, galleries: none},
		{name: "image files", folderIdx: folderIdxWithImageFiles, scenes: none, images: fileIDSet(imageFileIDs), galleries: none},
		{name: "gallery files", folderIdx: folderIdxWithGalleryFiles, scenes: none, images: none, galleries: fileIDSet(galleryFileIDs)},
		{name: "other files", folderIdx: folderIdxWithFiles, scenes: none, images: none, galleries: none},
	} {
		runWithRollbackTxn(t, tc.name, func(t *testing.T, ctx context.Context) {
			folderID := folderIDs[tc.folderIdx]

			got, err := db.File.GetFolderFileAssociations(ctx, folderID)
			require.NoError(t, err)

			assert.Equal(t, tc.scenes, got.SceneFiles)
			assert.Equal(t, tc.images, got.ImageFiles)
			assert.Equal(t, tc.galleries, got.GalleryFiles)

			// none of these folders has a gallery of its own
			assert.False(t, got.HasFolderGallery)

			// until one is created
			require.NoError(t, db.Gallery.Create(ctx, &models.CreateGalleryInput{
				Gallery: &models.Gallery{FolderID: &folderID},
			}))

			got, err = db.File.GetFolderFileAssociations(ctx, folderID)
			require.NoError(t, err)
			assert.True(t, got.HasFolderGallery)

			// which doesn't change the associations of the files
			assert.Equal(t, tc.scenes, got.SceneFiles)
			assert.Equal(t, tc.images, got.ImageFiles)
			assert.Equal(t, tc.galleries, got.GalleryFiles)
		})
	}
}
