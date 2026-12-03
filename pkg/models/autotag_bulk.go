package models

import "context"

// AutoTagSubject holds what file-based auto-tagging needs to know about a
// scene, image or gallery.
type AutoTagSubject struct {
	ID int

	// Path is the path of the object, as its Path field holds. It is empty
	// if the object has no path.
	Path string
	// DisplayName is the name of the object, as its DisplayName method gives
	DisplayName string
	// FileBased is true if the path is that of a file, rather than a folder
	FileBased bool

	// HasStudio is true if the object already has a studio
	HasStudio bool
	// PerformerIDs and TagIDs hold the performers and tags that the object
	// already has, if they were asked for
	PerformerIDs []int
	TagIDs       []int

	// PerformersLocked, StudioLocked and TagsLocked are true if the user has
	// locked the field against changes. Only scenes have lockable fields.
	PerformersLocked bool
	StudioLocked     bool
	TagsLocked       bool
}

// AutoTagSubjectOptions selects what is loaded for an AutoTagSubject.
type AutoTagSubjectOptions struct {
	PerformerIDs bool
	TagIDs       bool
}

// AutoTagUpdate holds what auto-tagging has found to add to a scene, image or
// gallery.
type AutoTagUpdate struct {
	ID int

	// PerformerIDs and TagIDs are added to those that the object has
	PerformerIDs []int
	TagIDs       []int
	// StudioID is set as the studio of the object, if it doesn't have one
	StudioID *int
}

// AutoTagBulkReaderWriter reads and updates many scenes, images or galleries
// at once for file-based auto-tagging. It is the bulk equivalent of loading
// each object and its performer and tag IDs, then calling UpdatePartial once
// for each performer, studio and tag that is added to it.
type AutoTagBulkReaderWriter interface {
	// FindAutoTagSubjects returns the subjects for the objects with the
	// given IDs, in the order of the IDs. IDs that don't exist are left out.
	FindAutoTagSubjects(ctx context.Context, ids []int, options AutoTagSubjectOptions) ([]*AutoTagSubject, error)

	// ApplyAutoTagUpdates applies the updates. It must be called within a
	// write transaction.
	ApplyAutoTagUpdates(ctx context.Context, updates []AutoTagUpdate) error
}
