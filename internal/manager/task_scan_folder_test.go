package manager

import (
	"context"
	"testing"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type folderAssociationGetter struct {
	associations *models.FolderFileAssociations
	calls        int
}

func (g *folderAssociationGetter) GetFolderFileAssociations(ctx context.Context, folderID models.FolderID) (*models.FolderFileAssociations, error) {
	g.calls++
	return g.associations, nil
}

func fileIDSet(ids ...models.FileID) map[models.FileID]struct{} {
	ret := make(map[models.FileID]struct{})
	for _, id := range ids {
		ret[id] = struct{}{}
	}
	return ret
}

func TestFolderHandlerRequiredFilter(t *testing.T) {
	// the filter reads whether to create galleries from folders
	prev := instance
	instance = &Manager{Config: config.InitializeEmpty()}
	t.Cleanup(func() { instance = prev })

	classifier := &fileClassifier{
		vidExt: []string{"mp4"},
		imgExt: []string{"jpg"},
		zipExt: []string{"zip"},
	}

	const dir = "/stash/dir"
	folder := &models.Folder{ID: 10, Path: dir}
	zipFileID := models.FileID(100)

	newFile := func(id models.FileID, basename string) *models.BaseFile {
		return &models.BaseFile{ID: id, Path: dir + "/" + basename, Basename: basename, ParentFolderID: folder.ID}
	}

	imageInZip := newFile(9, "inzip.jpg")
	imageInZip.ZipFileID = &zipFileID

	for _, tc := range []struct {
		name              string
		createFromFolders bool
		hasFolderGallery  bool
		file              *models.BaseFile
		want              bool
	}{
		// a handler is required if there is no object for the file
		{name: "video with scene", file: newFile(1, "a.mp4"), want: false},
		{name: "video without scene", file: newFile(2, "b.mp4"), want: true},
		{name: "image with image", file: newFile(3, "a.jpg"), want: false},
		{name: "image without image", file: newFile(4, "b.jpg"), want: true},
		{name: "zip with gallery", file: newFile(5, "a.zip"), want: false},
		{name: "zip without gallery", file: newFile(6, "b.zip"), want: true},
		{name: "other file", file: newFile(7, "a.txt"), want: false},
		// the associations are those of the kind of file
		{name: "video that is only associated with an image", file: newFile(3, "c.mp4"), want: true},

		// or if the folder of an image should have a gallery, and doesn't
		{name: "image in folder missing gallery", createFromFolders: true, file: newFile(3, "a.jpg"), want: true},
		{name: "image in folder with gallery", createFromFolders: true, hasFolderGallery: true, file: newFile(3, "a.jpg"), want: false},
		{name: "video in folder missing gallery", createFromFolders: true, file: newFile(1, "a.mp4"), want: false},
		{name: "image in zip in folder missing gallery", createFromFolders: true, file: imageInZip, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance.Config.SetInterface(config.CreateGalleriesFromFolders, tc.createFromFolders)

			getter := &folderAssociationGetter{
				associations: &models.FolderFileAssociations{
					SceneFiles:       fileIDSet(1),
					ImageFiles:       fileIDSet(3, 9),
					GalleryFiles:     fileIDSet(5),
					HasFolderGallery: tc.hasFolderGallery,
				},
			}

			f := &handlerRequiredFilter{
				fileClassifier:    classifier,
				AssociationGetter: getter,
			}

			scoped, err := f.ForFolder(context.Background(), folder)
			require.NoError(t, err)

			assert.Equal(t, tc.want, scoped.Accept(context.Background(), tc.file))
			// answering again doesn't query again
			assert.Equal(t, tc.want, scoped.Accept(context.Background(), tc.file))
			assert.Equal(t, 1, getter.calls)
		})
	}
}

func TestHandlerRequiredFilterForFolderWithoutBulkSupport(t *testing.T) {
	f := &handlerRequiredFilter{}

	// the filter itself is used, answering per file
	scoped, err := f.ForFolder(context.Background(), &models.Folder{ID: 1})
	require.NoError(t, err)
	assert.Same(t, f, scoped)
}

func TestFileClassifier(t *testing.T) {
	clips := config.StashConfigs{
		{Path: "/clips", ExcludeVideo: true},
		{Path: "/videos"},
	}

	for _, tc := range []struct {
		name        string
		createClips bool
		path        string
		video       bool
		image       bool
		zip         bool
	}{
		{name: "video", path: "/videos/a.MP4", video: true},
		{name: "image", path: "/videos/a.jpg", image: true},
		{name: "zip", path: "/videos/a.zip", zip: true},
		{name: "other", path: "/videos/a.txt"},
		{name: "video in library excluding videos", path: "/clips/a.mp4", video: true},
		{name: "video as image clip", createClips: true, path: "/clips/a.mp4", image: true},
		{name: "image in clip library", createClips: true, path: "/clips/a.jpg", image: true},
		{name: "video in other library with clips enabled", createClips: true, path: "/videos/a.mp4", video: true},
		{name: "video outside libraries with clips enabled", createClips: true, path: "/elsewhere/a.mp4", video: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &fileClassifier{
				vidExt:                     []string{"mp4"},
				imgExt:                     []string{"jpg"},
				zipExt:                     []string{"zip"},
				stashPaths:                 clips,
				createImageClipsFromVideos: tc.createClips,
			}

			assert.Equal(t, tc.video, c.useAsVideo(tc.path), "video")
			assert.Equal(t, tc.image, c.useAsImage(tc.path), "image")
			assert.Equal(t, tc.zip, c.isZip(tc.path), "zip")
		})
	}
}

func TestPurgeHandlerHasNone(t *testing.T) {
	scenes := func(a *models.FolderFileAssociations) map[models.FileID]struct{} { return a.SceneFiles }
	images := func(a *models.FolderFileAssociations) map[models.FileID]struct{} { return a.ImageFiles }

	h := &purgeHandler{}

	// nothing is known about a file until it has been prepared for
	assert.False(t, h.hasNone(1, scenes))

	h.prepared = fileIDSet(1, 2)
	h.associations = &models.FolderFileAssociations{
		SceneFiles:   fileIDSet(1),
		ImageFiles:   fileIDSet(),
		GalleryFiles: fileIDSet(),
	}

	// a file with a scene, and no images
	assert.False(t, h.hasNone(1, scenes))
	assert.True(t, h.hasNone(1, images))

	// a file with neither
	assert.True(t, h.hasNone(2, scenes))
	assert.True(t, h.hasNone(2, images))

	// a file that wasn't prepared for
	assert.False(t, h.hasNone(3, scenes))
	assert.False(t, h.hasNone(3, images))
}
