package register

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/starlinglab/integrity-v2/aa"
	"github.com/starlinglab/integrity-v2/preprocessor/proofmode"
)

const (
	// timestampSourceKey is the key under the payload's "custom" object that says where
	// assetTimestampCreated came from. It is only set when that isn't time_created.
	timestampSourceKey = "assetTimestampCreatedSource"
	// sourceProofGenerated is when the proof was made, not necessarily when the file was created.
	sourceProofGenerated = "ProofMode: Proof Generated"

	encKeySize = 32
)

// attGetter has the signature of aa.GetAttestation.
type attGetter func(cid, attr string, opts aa.GetAttOpts) (*aa.AttEntry, error)

// keyReader returns the existing encryption key for an attribute.
type keyReader func(cid, attr string) ([]byte, error)

// resolveTimeCreated returns the creation time to register as a Unix timestamp.
//
// ProofMode metadata can lack a "File Created" value, in which case time_created was stored as an
// empty string. Only then is the encrypted proofmode attribute's "Proof Generated" time used
// instead, and source is set to describe that. Otherwise source is empty.
func resolveTimeCreated(cid string, getAtt attGetter, readKey keyReader) (unix int64, source string, err error) {
	val, err := getAttValue(getAtt, cid, "time_created")
	if err != nil {
		return 0, "", err
	}
	timeCreated, ok := val.(string)
	if !ok {
		return 0, "", fmt.Errorf("schema error: time_created is not a string")
	}
	if timeCreated == "" {
		t, err := proofGeneratedTime(cid, getAtt, readKey)
		if err != nil {
			return 0, "", fmt.Errorf("time_created is empty and Proof Generated could not be used: %w", err)
		}
		return t.Unix(), sourceProofGenerated, nil
	}
	t, err := time.Parse(time.RFC3339, timeCreated)
	if err != nil {
		return 0, "", fmt.Errorf("schema error: time_created is not RFC3339: %w", err)
	}
	return t.Unix(), "", nil
}

// proofGeneratedTime decrypts the proofmode attribute and returns its "Proof Generated" time.
// Errors must not include any other decrypted data.
func proofGeneratedTime(cid string, getAtt attGetter, readKey keyReader) (time.Time, error) {
	const attr = "proofmode"
	errNoProofMode := errors.New("asset has no proofmode attribute")

	key, err := readKey(cid, attr)
	if err != nil {
		// Assets that aren't from ProofMode have no key either, so don't blame the key for those.
		_, attErr := getAtt(cid, attr, aa.GetAttOpts{LeaveEncrypted: true})
		if errors.Is(attErr, aa.ErrNotFound) {
			return time.Time{}, errNoProofMode
		}
		return time.Time{}, fmt.Errorf("error reading proofmode encryption key: %w", err)
	}

	att, err := getAtt(cid, attr, aa.GetAttOpts{EncKey: key})
	if errors.Is(err, aa.ErrNotFound) {
		return time.Time{}, errNoProofMode
	}
	if errors.Is(err, aa.ErrNeedsKey) {
		return time.Time{}, fmt.Errorf("proofmode attribute could not be decrypted with the stored key: %w", err)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("error getting attestation '%s': %w", attr, err)
	}

	// Structure is set by the folder preprocessor
	value, ok := att.Attestation.Value.(map[string]any)
	if !ok {
		return time.Time{}, errors.New("schema error: proofmode is not a map")
	}
	metadataJSON, ok := value["metadata"].(string)
	if !ok {
		return time.Time{}, errors.New("schema error: proofmode metadata is not a string")
	}
	var metadata proofmode.ProofModeAssetMetadata
	if err := json.Unmarshal([]byte(metadataJSON), &metadata); err != nil {
		return time.Time{}, errors.New("schema error: proofmode metadata is not valid JSON")
	}
	if metadata.ProofGenerated == "" {
		return time.Time{}, errors.New("proofmode metadata has no Proof Generated value")
	}
	t, err := time.Parse(time.RFC3339, metadata.ProofGenerated)
	if err != nil {
		return time.Time{}, fmt.Errorf("Proof Generated is not RFC3339: %w", err)
	}
	return t, nil
}

// readEncKey reads an existing attribute encryption key from dir. Unlike util.GenerateEncKey it
// never creates one, so registering (or a dry run) can't leave a bogus key behind.
func readEncKey(dir, cid, attr string) ([]byte, error) {
	if dir == "" {
		return nil, errors.New("enc_keys path is not configured, are you on the server?")
	}
	key, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%s_%s.key", cid, attr)))
	if err != nil {
		return nil, err
	}
	if len(key) != encKeySize {
		return nil, errors.New("key file is not the correct size")
	}
	return key, nil
}
