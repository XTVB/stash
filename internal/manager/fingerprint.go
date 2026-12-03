package manager

import (
	"errors"
	"fmt"
	"io"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/hash/md5"
	"github.com/stashapp/stash/pkg/hash/oshash"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
)

type fingerprintCalculator struct {
	Config *config.Config

	// classifier is a snapshot of the file type configuration
	classifier *fileClassifier
}

// requiredFingerprints returns the fingerprints that a file at the given path
// should have.
func (c *fingerprintCalculator) requiredFingerprints(path string) (oshash bool, md5 bool) {
	if !c.classifier.useAsVideo(path) {
		return false, true
	}

	// only calculate MD5 for videos if enabled in config
	return true, c.Config.IsCalculateMD5()
}

// IsMissingFingerprints implements file.MissingFingerprintChecker.
func (c *fingerprintCalculator) IsMissingFingerprints(f *models.BaseFile) bool {
	oshash, md5 := c.requiredFingerprints(f.Path)

	if oshash && f.Fingerprints.For(models.FingerprintTypeOshash) == nil {
		return true
	}

	return md5 && f.Fingerprints.For(models.FingerprintTypeMD5) == nil
}

func (c *fingerprintCalculator) calculateOshash(f *models.BaseFile, o file.Opener) (*models.Fingerprint, error) {
	r, err := o.Open()
	if err != nil {
		return nil, fmt.Errorf("opening file: %w", err)
	}

	defer r.Close()

	rc, isRC := r.(io.ReadSeeker)
	if !isRC {
		return nil, errors.New("cannot calculate oshash for non-readcloser")
	}

	hash, err := oshash.FromReader(rc, f.Size)
	if err != nil {
		return nil, fmt.Errorf("calculating oshash: %w", err)
	}

	return &models.Fingerprint{
		Type:        models.FingerprintTypeOshash,
		Fingerprint: hash,
	}, nil
}

func (c *fingerprintCalculator) calculateMD5(o file.Opener) (*models.Fingerprint, error) {
	r, err := o.Open()
	if err != nil {
		return nil, fmt.Errorf("opening file: %w", err)
	}

	defer r.Close()

	hash, err := md5.FromReader(r)
	if err != nil {
		return nil, fmt.Errorf("calculating md5: %w", err)
	}

	return &models.Fingerprint{
		Type:        models.FingerprintTypeMD5,
		Fingerprint: hash,
	}, nil
}

func (c *fingerprintCalculator) CalculateFingerprints(f *models.BaseFile, o file.Opener, useExisting bool) ([]models.Fingerprint, error) {
	var ret []models.Fingerprint
	calculateOshash, calculateMD5 := c.requiredFingerprints(f.Path)

	if calculateOshash {
		var (
			fp  *models.Fingerprint
			err error
		)

		if useExisting {
			fp = f.Fingerprints.For(models.FingerprintTypeOshash)
		}

		if fp == nil {
			// calculate oshash first
			fp, err = c.calculateOshash(f, o)
			if err != nil {
				return nil, err
			}
		}

		ret = append(ret, *fp)
	}

	if calculateMD5 {
		var (
			fp  *models.Fingerprint
			err error
		)

		if useExisting {
			fp = f.Fingerprints.For(models.FingerprintTypeMD5)
		}

		if fp == nil {
			if useExisting {
				// log to indicate missing fingerprint is being calculated
				logger.Infof("Calculating checksum for %s ...", f.Path)
			}

			fp, err = c.calculateMD5(o)
			if err != nil {
				return nil, err
			}
		}

		ret = append(ret, *fp)
	}

	return ret, nil
}
