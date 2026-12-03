package models

import "context"

// The interfaces in this file read, in one query each, what the task that
// cleans generated files otherwise looks up once for every generated file.
// They are optional: a store that doesn't implement them is queried per file.

// ObjectFingerprintLister lists the fingerprints of the files of every scene,
// or of every image.
type ObjectFingerprintLister interface {
	// AllFingerprints returns the fingerprints of the given type of every
	// file that is associated with an object.
	AllFingerprints(ctx context.Context, fingerprintType string) (map[string]struct{}, error)
}

// SceneMarkerSecondsLister lists the markers of every scene.
type SceneMarkerSecondsLister interface {
	// AllSecondsBySceneFingerprint returns the time of every marker, in
	// whole seconds, by each fingerprint of the given type of the files of
	// the scene that the marker is in.
	AllSecondsBySceneFingerprint(ctx context.Context, fingerprintType string) (map[string]map[int]struct{}, error)
}

// BlobChecksumLister lists every blob.
type BlobChecksumLister interface {
	// AllChecksums returns the checksum of every blob entry.
	AllChecksums(ctx context.Context) (map[string]struct{}, error)
}

// GalleryGeneratedCoverLister lists the galleries that have a generated
// cover.
type GalleryGeneratedCoverLister interface {
	// AllGeneratedCoverIDs returns the ID of every gallery that has a
	// generated cover.
	AllGeneratedCoverIDs(ctx context.Context) ([]int, error)
}
