package task

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/gallery"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/mocks"
	"github.com/stashapp/stash/pkg/models/paths"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// The hashes of the objects that the generated files in the tests are for.
const (
	// images, by checksum
	imageInUse = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa01"
	// an image that was added after the task started
	imageAdded  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa02"
	imageUnused = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb03"

	// scenes, by oshash
	sceneInUse  = "cccccccccccccc01"
	sceneAdded  = "cccccccccccccc02"
	sceneUnused = "dddddddddddddd03"

	blobInUse  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeee01"
	blobAdded  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeee02"
	blobUnused = "ffffffffffffffffffffffffffffff03"
)

func hashSet(hashes ...string) map[string]struct{} {
	ret := make(map[string]struct{})
	for _, h := range hashes {
		ret[h] = struct{}{}
	}
	return ret
}

// The stores below can list everything that is in use, as the database
// stores can.

type listingImageStore struct {
	*mocks.ImageReaderWriter
}

func (s *listingImageStore) AllFingerprints(ctx context.Context, fingerprintType string) (map[string]struct{}, error) {
	if fingerprintType != models.FingerprintTypeMD5 {
		return nil, nil
	}
	return hashSet(imageInUse), nil
}

type listingSceneStore struct {
	*mocks.SceneReaderWriter
}

func (s *listingSceneStore) AllFingerprints(ctx context.Context, fingerprintType string) (map[string]struct{}, error) {
	if fingerprintType != models.FingerprintTypeOshash {
		return nil, nil
	}
	return hashSet(sceneInUse), nil
}

type listingMarkerStore struct {
	*mocks.SceneMarkerReaderWriter
}

func (s *listingMarkerStore) AllSecondsBySceneFingerprint(ctx context.Context, fingerprintType string) (map[string]map[int]struct{}, error) {
	return map[string]map[int]struct{}{
		sceneInUse: {10: {}, 20: {}},
	}, nil
}

// listingGalleryStore lists the galleries that have a generated cover.
type listingGalleryStore struct {
	*mocks.GalleryReaderWriter
}

// The galleries in the tests: one with a generated cover, and one that
// exists, but doesn't have a generated cover. The cover files of both of
// those, and of a gallery that doesn't exist, are there to begin with.
const (
	galleryWithCover    = 1
	galleryWithoutCover = 2
	galleryDeleted      = 3
)

func (s *listingGalleryStore) AllGeneratedCoverIDs(ctx context.Context) ([]int, error) {
	return []int{galleryWithCover}, nil
}

// blobEntries is a BlobCleaner that is queried for each checksum.
type blobEntries struct {
	mu sync.Mutex
	// queried holds the checksums that were looked up individually
	queried []string
}

func (b *blobEntries) EntryExists(ctx context.Context, checksum string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.queried = append(b.queried, checksum)
	return checksum == blobInUse || checksum == blobAdded, nil
}

// listingBlobEntries is a BlobCleaner that can also list every entry.
type listingBlobEntries struct {
	blobEntries
}

func (b *listingBlobEntries) AllChecksums(ctx context.Context) (map[string]struct{}, error) {
	return hashSet(blobInUse), nil
}

type cleanGeneratedTest struct {
	job   *CleanGeneratedJob
	db    *mocks.Database
	blobs *blobEntries

	// kept and deleted hold the generated files that are expected to be
	// kept, and to be deleted
	kept    []string
	deleted []string

	// sceneQueries is the number of times that the scene that is in use
	// was queried for
	sceneQueries int
}

func writeTestFile(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, os.WriteFile(path, []byte("x"), 0644))
}

// newCleanGeneratedTest creates generated files for objects that are in use,
// that were added after the task started, and that no longer exist. If
// listing is true, the stores can list everything that is in use, in which
// case nothing that they list may be queried for individually.
func newCleanGeneratedTest(t *testing.T, listing bool, parallelism int) *cleanGeneratedTest {
	t.Helper()

	root := t.TempDir()
	p := paths.NewPaths(filepath.Join(root, "generated"), filepath.Join(root, "blobs"))

	db := mocks.NewDatabase()
	repo := db.Repository()

	ret := &cleanGeneratedTest{db: db}

	// there is no other way to find the galleries that have generated
	// covers
	repo.Gallery = &listingGalleryStore{db.Gallery}

	var blobCleaner BlobCleaner
	if listing {
		repo.Image = &listingImageStore{db.Image}
		repo.Scene = &listingSceneStore{db.Scene}
		repo.SceneMarker = &listingMarkerStore{db.SceneMarker}

		b := &listingBlobEntries{}
		ret.blobs = &b.blobEntries
		blobCleaner = b
	} else {
		ret.blobs = &blobEntries{}
		blobCleaner = ret.blobs
	}

	scene := &models.Scene{ID: 1}
	byHash := func(hash string) interface{} {
		return mock.MatchedBy(func(fp []models.Fingerprint) bool {
			return len(fp) == 1 && fp[0].Type == models.FingerprintTypeOshash && fp[0].Fingerprint == hash
		})
	}

	// what is in the database. An object that the stores list is only
	// queried for if they can't list.
	db.Image.On("FindByChecksum", mock.Anything, imageAdded).Return([]*models.Image{{ID: 2}}, nil).Maybe()
	db.Image.On("FindByChecksum", mock.Anything, imageUnused).Return(nil, nil).Maybe()
	db.Scene.On("FindByFingerprints", mock.Anything, byHash(sceneAdded)).Return([]*models.Scene{{ID: 2}}, nil).Maybe()
	db.Scene.On("FindByFingerprints", mock.Anything, byHash(sceneUnused)).Return(nil, nil).Maybe()
	db.SceneMarker.On("FindBySceneID", mock.Anything, 2).Return([]*models.SceneMarker{{Seconds: 5}}, nil).Maybe()

	// an image that the stores list is never queried for
	inUseImage := db.Image.On("FindByChecksum", mock.Anything, imageInUse).Return([]*models.Image{{ID: 1}}, nil).Maybe()
	if listing {
		inUseImage.Run(func(args mock.Arguments) {
			t.Errorf("an image that the store lists was queried for")
		})
	}

	// a scene that the stores list is queried for once, along with its
	// markers: for the marker file that isn't for one of its markers, which
	// is checked for before it is deleted
	db.Scene.On("FindByFingerprints", mock.Anything, byHash(sceneInUse)).Return([]*models.Scene{scene}, nil).Maybe().
		Run(func(args mock.Arguments) {
			ret.sceneQueries++
		})
	db.SceneMarker.On("FindBySceneID", mock.Anything, 1).Return([]*models.SceneMarker{{Seconds: 10.5}, {Seconds: 20}}, nil).Maybe()

	keep := func(path string) {
		writeTestFile(t, path)
		ret.kept = append(ret.kept, path)
	}
	remove := func(path string) {
		writeTestFile(t, path)
		ret.deleted = append(ret.deleted, path)
	}

	// image thumbnails
	keep(p.Generated.GetThumbnailPath(imageInUse, 640))
	keep(p.Generated.GetThumbnailPath(imageAdded, 640))
	remove(p.Generated.GetThumbnailPath(imageUnused, 640))
	remove(p.Generated.GetClipPreviewPath(imageUnused, 640))
	// files that aren't thumbnails are left alone
	keep(filepath.Join(filepath.Dir(p.Generated.GetThumbnailPath(imageUnused, 640)), "notes.txt"))
	keep(filepath.Join(p.Generated.Thumbnails, "readme.txt"))

	// scene screenshots, previews, sprites and transcodes
	for _, hash := range []string{sceneInUse, sceneAdded, sceneUnused} {
		add := keep
		if hash == sceneUnused {
			add = remove
		}

		add(p.Scene.GetLegacyScreenshotPath(hash))
		add(p.Scene.GetVideoPreviewPath(hash))
		add(p.Scene.GetWebpPreviewPath(hash))
		add(p.Scene.GetSpriteImageFilePath(hash))
		add(p.Scene.GetSpriteVttFilePath(hash))
		add(p.Scene.GetTranscodePath(hash))
	}
	keep(filepath.Join(p.Generated.Screenshots, "unknown.txt"))

	// scene markers
	keep(p.SceneMarkers.GetVideoPreviewPath(sceneInUse, 10))
	keep(p.SceneMarkers.GetScreenshotPath(sceneInUse, 20))
	// the scene has no marker at this time
	remove(p.SceneMarkers.GetWebpPreviewPath(sceneInUse, 30))
	keep(p.SceneMarkers.GetVideoPreviewPath(sceneAdded, 5))
	remove(p.SceneMarkers.GetVideoPreviewPath(sceneAdded, 6))
	// the directory for a scene that no longer exists is removed entirely
	remove(p.SceneMarkers.GetVideoPreviewPath(sceneUnused, 10))
	remove(filepath.Join(p.SceneMarkers.GetFolderPath(sceneUnused), "anything.txt"))

	// generated gallery covers
	coverPath := func(galleryID int) string {
		return p.Generated.GetGalleryContactSheetPath(gallery.ContactSheetHash(galleryID))
	}
	keep(coverPath(galleryWithCover))
	remove(coverPath(galleryWithoutCover))
	remove(coverPath(galleryDeleted))
	// files that aren't covers are left alone
	coverDir := filepath.Dir(coverPath(galleryDeleted))
	keep(filepath.Join(coverDir, ".DS_Store"))
	keep(filepath.Join(coverDir, "abcdef.jpg"))
	keep(filepath.Join(coverDir, gallery.ContactSheetHash(galleryDeleted)+".png"))
	keep(filepath.Join(p.Generated.GalleryCovers, "readme.txt"))

	// blobs
	blobPath := func(checksum string) string {
		return filepath.Join(p.Blobs, checksum[0:2], checksum[2:4], checksum)
	}
	keep(blobPath(blobInUse))
	keep(blobPath(blobAdded))
	remove(blobPath(blobUnused))
	// a directory that isn't for a hash prefix is not looked in
	keep(filepath.Join(p.Blobs, "other", blobUnused))

	ret.job = &CleanGeneratedJob{
		Options: CleanGeneratedOptions{
			BlobFiles:       true,
			Sprites:         true,
			Screenshots:     true,
			Transcodes:      true,
			Markers:         true,
			ImageThumbnails: true,
			GalleryCovers:   true,
		},
		Paths:                    &p,
		BlobsStorageType:         config.BlobStorageTypeFilesystem,
		VideoFileNamingAlgorithm: models.HashAlgorithmOshash,
		BlobCleaner:              blobCleaner,
		Repository:               repo,
		Parallelism:              parallelism,
	}

	return ret
}

func exists(t *testing.T, path string) bool {
	t.Helper()

	_, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestCleanGenerated(t *testing.T) {
	for _, tc := range []struct {
		name        string
		listing     bool
		parallelism int
	}{
		{"stores list what is in use", true, 0},
		{"stores list what is in use, concurrently", true, 8},
		{"stores are queried for each file", false, 0},
		{"stores are queried for each file, concurrently", false, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			test := newCleanGeneratedTest(t, tc.listing, tc.parallelism)

			require.NoError(t, test.job.Execute(context.Background(), &job.Progress{}))

			for _, path := range test.kept {
				assert.True(t, exists(t, path), "%s should have been kept", path)
			}
			for _, path := range test.deleted {
				assert.False(t, exists(t, path), "%s should have been deleted", path)
			}

			// the directory for the markers of the scene that no longer
			// exists is gone
			assert.False(t, exists(t, test.job.Paths.SceneMarkers.GetFolderPath(sceneUnused)))

			// what the stores list isn't queried for, other than for the
			// marker file of the scene that has no marker
			if tc.listing {
				assert.NotContains(t, test.blobs.queried, blobInUse)
				assert.Equal(t, 1, test.sceneQueries)
			} else {
				// once for each of its generated files, and for its
				// directory of marker files
				assert.Equal(t, 7, test.sceneQueries)
			}
			assert.Contains(t, test.blobs.queried, blobUnused)
			assert.Contains(t, test.blobs.queried, blobAdded)
		})
	}
}

func TestCleanGeneratedDryRun(t *testing.T) {
	for _, listing := range []bool{true, false} {
		test := newCleanGeneratedTest(t, listing, 4)
		test.job.Options.DryRun = true

		require.NoError(t, test.job.Execute(context.Background(), &job.Progress{}))

		for _, path := range append(test.kept, test.deleted...) {
			assert.True(t, exists(t, path), "%s should not have been deleted in a dry run", path)
		}
	}
}

// TestCleanGeneratedSelection checks that only the kinds of file that are
// selected are cleaned.
func TestCleanGeneratedSelection(t *testing.T) {
	test := newCleanGeneratedTest(t, true, 0)
	test.job.Options = CleanGeneratedOptions{ImageThumbnails: true}

	require.NoError(t, test.job.Execute(context.Background(), &job.Progress{}))

	p := test.job.Paths
	assert.False(t, exists(t, p.Generated.GetThumbnailPath(imageUnused, 640)))
	assert.True(t, exists(t, p.Scene.GetLegacyScreenshotPath(sceneUnused)))
	assert.True(t, exists(t, p.SceneMarkers.GetVideoPreviewPath(sceneUnused, 10)))
	assert.True(t, exists(t, p.Generated.GetGalleryContactSheetPath(gallery.ContactSheetHash(galleryDeleted))))
	assert.Empty(t, test.blobs.queried)
}

// TestCleanGeneratedGalleryCovers checks that only the gallery covers are
// cleaned when only they are selected.
func TestCleanGeneratedGalleryCovers(t *testing.T) {
	test := newCleanGeneratedTest(t, true, 4)
	test.job.Options = CleanGeneratedOptions{GalleryCovers: true}

	require.NoError(t, test.job.Execute(context.Background(), &job.Progress{}))

	p := test.job.Paths
	cover := func(galleryID int) string {
		return p.Generated.GetGalleryContactSheetPath(gallery.ContactSheetHash(galleryID))
	}

	assert.True(t, exists(t, cover(galleryWithCover)))
	assert.False(t, exists(t, cover(galleryWithoutCover)))
	assert.False(t, exists(t, cover(galleryDeleted)))

	// nothing else is touched
	assert.True(t, exists(t, p.Generated.GetThumbnailPath(imageUnused, 640)))
	assert.True(t, exists(t, p.Scene.GetLegacyScreenshotPath(sceneUnused)))
	assert.Empty(t, test.blobs.queried)
}

// TestCleanGeneratedGalleryCoversNotListed checks that no gallery covers are
// deleted if the galleries that have generated covers can't be found.
func TestCleanGeneratedGalleryCoversNotListed(t *testing.T) {
	test := newCleanGeneratedTest(t, true, 0)
	test.job.Options = CleanGeneratedOptions{GalleryCovers: true}
	test.job.Repository.Gallery = test.db.Gallery

	require.NoError(t, test.job.Execute(context.Background(), &job.Progress{}))

	p := test.job.Paths
	for _, id := range []int{galleryWithCover, galleryWithoutCover, galleryDeleted} {
		assert.True(t, exists(t, p.Generated.GetGalleryContactSheetPath(gallery.ContactSheetHash(id))), "cover of gallery %d", id)
	}
}

func TestGetGalleryCoverFileHash(t *testing.T) {
	j := &CleanGeneratedJob{}
	hash := gallery.ContactSheetHash(7)

	for _, tc := range []struct {
		basename string
		want     string
	}{
		{hash + ".jpg", hash},
		{strings.ToUpper(hash) + ".jpg", hash},
		{hash + ".png", ""},
		{hash, ""},
		{hash[1:] + ".jpg", ""},
		{hash + "0.jpg", ""},
		{strings.Repeat("z", 64) + ".jpg", ""},
		{".DS_Store", ""},
		{".jpg", ""},
	} {
		got, err := j.getGalleryCoverFileHash(tc.basename)
		assert.Equal(t, tc.want, got, tc.basename)
		assert.Equal(t, tc.want == "", err != nil, tc.basename)
	}
}
