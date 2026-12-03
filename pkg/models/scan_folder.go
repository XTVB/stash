package models

import "context"

// FolderFileAssociations describes how the files directly within a folder
// are associated with scenes, images and galleries.
type FolderFileAssociations struct {
	// SceneFiles, ImageFiles and GalleryFiles hold the IDs of the files that
	// at least one scene, image or gallery is associated with respectively.
	SceneFiles   map[FileID]struct{}
	ImageFiles   map[FileID]struct{}
	GalleryFiles map[FileID]struct{}

	// HasFolderGallery is true if there is a gallery based on the folder
	// itself.
	HasFolderGallery bool
}

// FolderFileAssociationGetter gets the object associations for all of the
// files in a folder at once. It is the bulk equivalent of calling
// CountByFileID on the scene, image and gallery stores for each file.
type FolderFileAssociationGetter interface {
	GetFolderFileAssociations(ctx context.Context, folderID FolderID) (*FolderFileAssociations, error)
}

// FileAssociationGetter gets the object associations for a number of files at
// once. HasFolderGallery is not set in the result.
type FileAssociationGetter interface {
	GetFileAssociations(ctx context.Context, fileIDs []FileID) (*FolderFileAssociations, error)
}
