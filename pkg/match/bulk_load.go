package match

import (
	"context"

	"github.com/stashapp/stash/pkg/models"
)

// loadAllAliases loads aliases for the given ids. Uses the reader's bulk
// GetAllAliases method when available (avoiding the N+1 per-id roundtrip);
// otherwise falls back to per-id GetAliases.
func loadAllAliases(ctx context.Context, reader models.AliasLoader, ids []int) (map[int][]string, error) {
	if bulk, ok := reader.(models.AllAliasLoader); ok {
		return bulk.GetAllAliases(ctx)
	}
	ret := make(map[int][]string, len(ids))
	for _, id := range ids {
		a, err := reader.GetAliases(ctx, id)
		if err != nil {
			return nil, err
		}
		if len(a) > 0 {
			ret[id] = a
		}
	}
	return ret, nil
}

// AutoTagPerformers returns the performers that are auto-tagged: all of
// those that are not set to be ignored.
func AutoTagPerformers(ctx context.Context, reader models.PerformerQueryer) ([]*models.Performer, error) {
	ignoreAutoTag := false
	perPage := -1
	ret, _, err := reader.Query(ctx, &models.PerformerFilterType{
		IgnoreAutoTag: &ignoreAutoTag,
	}, &models.FindFilterType{PerPage: &perPage})
	return ret, err
}

// AutoTagStudios returns the studios that are auto-tagged, with their
// aliases: all of those that are not set to be ignored.
func AutoTagStudios(ctx context.Context, reader models.StudioAutoTagQueryer) ([]BulkStudio, error) {
	ignoreAutoTag := false
	perPage := -1
	studios, _, err := reader.Query(ctx, &models.StudioFilterType{
		IgnoreAutoTag: &ignoreAutoTag,
	}, &models.FindFilterType{PerPage: &perPage})
	if err != nil {
		return nil, err
	}

	return WithStudioAliases(ctx, reader, studios)
}

// AutoTagTags returns the tags that are auto-tagged, with their aliases: all
// of those that are not set to be ignored.
func AutoTagTags(ctx context.Context, reader models.TagAutoTagQueryer) ([]BulkTag, error) {
	ignoreAutoTag := false
	perPage := -1
	tags, _, err := reader.Query(ctx, &models.TagFilterType{
		IgnoreAutoTag: &ignoreAutoTag,
	}, &models.FindFilterType{PerPage: &perPage})
	if err != nil {
		return nil, err
	}

	return WithTagAliases(ctx, reader, tags)
}

// WithStudioAliases returns the studios with their aliases.
func WithStudioAliases(ctx context.Context, reader models.AliasLoader, studios []*models.Studio) ([]BulkStudio, error) {
	ids := make([]int, len(studios))
	for i, s := range studios {
		ids[i] = s.ID
	}

	aliases, err := loadAllAliases(ctx, reader, ids)
	if err != nil {
		return nil, err
	}

	ret := make([]BulkStudio, len(studios))
	for i, s := range studios {
		ret[i] = BulkStudio{Studio: s, Aliases: aliases[s.ID]}
	}

	return ret, nil
}

// WithTagAliases returns the tags with their aliases.
func WithTagAliases(ctx context.Context, reader models.AliasLoader, tags []*models.Tag) ([]BulkTag, error) {
	ids := make([]int, len(tags))
	for i, t := range tags {
		ids[i] = t.ID
	}

	aliases, err := loadAllAliases(ctx, reader, ids)
	if err != nil {
		return nil, err
	}

	ret := make([]BulkTag, len(tags))
	for i, t := range tags {
		ret[i] = BulkTag{Tag: t, Aliases: aliases[t.ID]}
	}

	return ret, nil
}
