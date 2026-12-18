package register

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/starlinglab/integrity-v2/aa"
)

const (
	tsCid            = "bafyTestCid"
	validTimeCreated = "2026-07-16T10:30:00Z"
	validProof       = `{"File Created":"","Proof Generated":"2026-07-16T12:00:00+02:00","Note":"secret-note"}`
)

var tsKey = bytes.Repeat([]byte{7}, encKeySize)

// fakeAtts is an in-memory stand-in for AuthAttr. Like the real one, reading the proofmode
// attribute requires the right key.
type fakeAtts struct {
	values         map[string]any
	proofmodeReads int
}

func (f *fakeAtts) get(_, attr string, opts aa.GetAttOpts) (*aa.AttEntry, error) {
	if attr == "proofmode" {
		f.proofmodeReads++
	}
	v, ok := f.values[attr]
	if !ok {
		return nil, aa.ErrNotFound
	}
	if attr == "proofmode" && !opts.LeaveEncrypted && !bytes.Equal(opts.EncKey, tsKey) {
		return nil, aa.ErrNeedsKey
	}
	var e aa.AttEntry
	e.Attestation.Value = v
	return &e, nil
}

func newFakeAtts(timeCreated, proofmode any) *fakeAtts {
	f := &fakeAtts{values: map[string]any{
		"media_type":   "image/jpeg",
		"sha256":       "abc",
		"name":         "a name",
		"time_created": timeCreated,
	}}
	if proofmode != nil {
		f.values["proofmode"] = proofmode
	}
	return f
}

func goodKey(_, _ string) ([]byte, error) { return tsKey, nil }

// setCardano sets the flag globals that the payload depends on.
func setCardano(t *testing.T) {
	t.Helper()
	oldChain, oldTestnet := chain, testnet
	chain, testnet = chainCardano, false
	t.Cleanup(func() { chain, testnet = oldChain, oldTestnet })
}

func payloadJSON(t *testing.T, f *fakeAtts, attrs []string, readKey keyReader) string {
	t.Helper()
	data, err := buildRequestData(tsCid, attrs, "", f.get, readKey)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPayloadValidTimeCreated(t *testing.T) {
	setCardano(t)
	f := newFakeAtts(validTimeCreated, map[string]any{"metadata": validProof})
	noKey := func(_, _ string) ([]byte, error) {
		t.Error("key was read although time_created is valid")
		return nil, errors.New("unexpected")
	}

	const base = `{"abstract":null,"assetCid":"bafyTestCid","assetCreator":"Starling Lab",` +
		`"assetSha256":"abc","assetTimestampCreated":1784197800,`
	const rest = `"encodingFormat":"image/jpeg","headline":"a name","testnet":false}`

	if got, want := payloadJSON(t, f, nil, noKey), base+rest; got != want {
		t.Errorf("payload without --include:\n got %s\nwant %s", got, want)
	}
	if got, want := payloadJSON(t, f, []string{"sha256"}, noKey), base+`"custom":{"sha256":"abc"},`+rest; got != want {
		t.Errorf("payload with --include:\n got %s\nwant %s", got, want)
	}
	if f.proofmodeReads != 0 {
		t.Error("proofmode was read although time_created is valid")
	}
}

func TestPayloadProofGeneratedFallback(t *testing.T) {
	for _, c := range []string{chainCardano, "numbers"} {
		for _, attrs := range [][]string{nil, {"media_type", "sha256"}} {
			t.Run(c+"/"+strings.Join(attrs, ","), func(t *testing.T) {
				setCardano(t)
				chain = c
				f := newFakeAtts("", map[string]any{"metadata": validProof, "pubkey": "secret-key"})
				got := payloadJSON(t, f, attrs, goodKey)

				var p struct {
					Created int64             `json:"assetTimestampCreated"`
					Custom  map[string]string `json:"custom"`
				}
				if err := json.Unmarshal([]byte(got), &p); err != nil {
					t.Fatal(err)
				}
				if want := time.Date(2026, 7, 16, 10, 0, 0, 0, time.UTC).Unix(); p.Created != want {
					t.Errorf("assetTimestampCreated = %d, want %d", p.Created, want)
				}
				if p.Custom[timestampSourceKey] != sourceProofGenerated {
					t.Errorf("missing source label in %s", got)
				}
				if len(p.Custom) != len(attrs)+1 {
					t.Errorf("unexpected custom fields: %v", p.Custom)
				}
				if strings.Contains(got, "secret") {
					t.Errorf("decrypted proofmode data leaked into payload: %s", got)
				}
			})
		}
	}
}

func TestPayloadNoUsableTimestamp(t *testing.T) {
	setCardano(t)
	missingKey := func(_, _ string) ([]byte, error) { return nil, os.ErrNotExist }
	wrongKey := func(_, _ string) ([]byte, error) { return []byte("wrong"), nil }
	meta := func(s string) any { return map[string]any{"metadata": s} }

	const fallbackErr = "time_created is empty and Proof Generated could not be used"
	tests := []struct {
		name        string
		timeCreated any
		proofmode   any
		readKey     keyReader
		want        []string
	}{
		{"no proofmode", "", nil, goodKey, []string{fallbackErr, "no proofmode attribute"}},
		{"no proofmode or key", "", nil, missingKey, []string{fallbackErr, "no proofmode attribute"}},
		{"missing key", "", meta(validProof), missingKey, []string{fallbackErr, "error reading proofmode encryption key"}},
		{"wrong key", "", meta(validProof), wrongKey, []string{fallbackErr, "could not be decrypted"}},
		{"not a map", "", "secret", goodKey, []string{fallbackErr, "not a map"}},
		{"no metadata", "", map[string]any{}, goodKey, []string{fallbackErr, "metadata is not a string"}},
		{"bad JSON", "", meta("secret"), goodKey, []string{fallbackErr, "not valid JSON"}},
		{"empty value", "", meta(`{"Note":"secret"}`), goodKey, []string{fallbackErr, "no Proof Generated value"}},
		{"invalid value", "", meta(`{"Proof Generated":"yesterday","Note":"secret"}`), goodKey, []string{fallbackErr, "Proof Generated is not RFC3339"}},
		// These must not fall back
		{"malformed time_created", "yesterday", meta(validProof), goodKey, []string{"schema error: time_created is not RFC3339"}},
		{"non-string time_created", 5, meta(validProof), goodKey, []string{"schema error: time_created is not a string"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := buildRequestData(tsCid, nil, "", newFakeAtts(tt.timeCreated, tt.proofmode).get, tt.readKey)
			if err == nil {
				t.Fatalf("expected an error, got payload %v", data)
			}
			if data != nil {
				t.Errorf("expected no payload with error, got %v", data)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error leaks decrypted data: %v", err)
			}
		})
	}
}

func TestReadEncKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, tsCid+"_proofmode.key")

	if _, err := readEncKey("", tsCid, "proofmode"); err == nil {
		t.Error("expected an error when enc_keys is not configured")
	}
	if _, err := readEncKey(dir, tsCid, "proofmode"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing key: got %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Error("reading a missing key created a file")
	}
	if err := os.WriteFile(path, []byte("short"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readEncKey(dir, tsCid, "proofmode"); err == nil {
		t.Error("expected an error for a wrong-sized key")
	}
	if err := os.WriteFile(path, tsKey, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readEncKey(dir, tsCid, "proofmode")
	if err != nil || !bytes.Equal(got, tsKey) {
		t.Errorf("got %v, %v", got, err)
	}
}
