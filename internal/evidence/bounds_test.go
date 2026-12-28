package evidence

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/saivedant169/AegisFlow/internal/authz"
	"github.com/saivedant169/AegisFlow/internal/envelope"
)

// Invariants: evidence uses bounded memory; at the bound, a record is either safely in
// the archive or openly refused, never dropped; an export never contains secrets or
// another tenant's records.

func bounded(t *testing.T, limits Limits) *SessionChain {
	t.Helper()
	c, err := NewBoundedChain("s", "t1", limits)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func memoryUse(c *SessionChain) (records int, size int64) {
	for _, r := range c.Records() {
		data, _ := json.Marshal(r)
		size += int64(len(data))
		records++
	}
	return records, size
}

func archiveOf(t *testing.T, c *SessionChain) []byte {
	t.Helper()
	data, err := os.ReadFile(c.archive.path())
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestFullChainWithoutArchiveRefusesAndKeepsEverything(t *testing.T) {
	c := bounded(t, Limits{MaxRecords: 3})
	for i := range 3 {
		if err := c.Ready(); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Record(testEnv(fmt.Sprint(i), envelope.DecisionAllow)); err != nil {
			t.Fatalf("record %d of 3: %v", i, err)
		}
	}
	before := c.Records()
	for range 2 {
		env := testEnv("late", envelope.DecisionAllow)
		if rec, err := c.Record(env); !errors.Is(err, ErrCapacity) || rec != nil || env.EvidenceHash != "" {
			t.Fatalf("want ErrCapacity and no record, got %+v, %v", rec, err)
		}
	}
	if !errors.Is(c.Ready(), ErrCapacity) {
		t.Fatal("Ready must report a full chain")
	}
	after, m := c.Records(), c.Manifest()
	if len(after) != 3 || after[0].Hash != before[0].Hash || after[2].Hash != before[2].Hash {
		t.Fatal("a refused record must not change the chain")
	}
	if !m.ChainValid || m.TotalActions != 3 || m.RefusedRecords != 2 {
		t.Fatalf("the refusals must be visible: %+v", m)
	}
}

func TestByteLimit(t *testing.T) {
	env := testEnv("x", envelope.DecisionAllow)
	env.Parameters = map[string]any{"text": strings.Repeat("a", 10_000)}
	c := bounded(t, Limits{MaxBytes: 25_000})
	for range 2 {
		if _, err := c.Record(env); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Record(env); !errors.Is(err, ErrCapacity) {
		t.Fatalf("got %v", err)
	}
	// One record that is larger than all of the memory is refused even with an archive.
	env.Parameters["text"] = strings.Repeat("a", 30_000)
	c = bounded(t, Limits{MaxBytes: 25_000, ArchiveDir: t.TempDir()})
	if _, err := c.Record(env); !errors.Is(err, ErrCapacity) {
		t.Fatalf("got %v", err)
	}
	if len(archiveOf(t, c)) != 0 {
		t.Fatal("a refused record must not be in the archive")
	}
}

func TestArchiveKeepsWhatLeavesMemory(t *testing.T) {
	const total = 500
	c := bounded(t, Limits{MaxRecords: 20, MaxBytes: 9_000, ArchiveDir: t.TempDir()})
	for i := range total {
		env := testEnv(fmt.Sprint("tool", i), envelope.DecisionAllow)
		env.Parameters = map[string]any{"big": json.Number("9007199254740993"), "ratio": 0.1, "exp": 1e21, "html": "<&>", "list": []string{"a"}, "nil": nil}
		if _, err := c.Record(env); err != nil {
			t.Fatal(err)
		}
		if records, size := memoryUse(c); records > 20 || size > 9_000 {
			t.Fatalf("after %d records: %d in memory, %d bytes", i+1, records, size)
		}
	}
	if cap(c.records) > 200 {
		t.Fatalf("the slice keeps growing: capacity %d", cap(c.records))
	}

	archive := archiveOf(t, c)
	if result, err := VerifyArchive(bytes.NewReader(archive)); err != nil || !result.Valid || result.TotalRecords != total {
		t.Fatalf("archive: %+v, %v", result, err)
	}
	m := c.Manifest()
	if m.TotalActions != total || m.Allowed != total || m.ArchivedRecords != total-len(c.Records()) || !m.ChainValid || m.RefusedRecords != 0 {
		t.Fatalf("manifest: %+v", m)
	}

	// The export continues exactly where the archived part ends.
	data, _ := c.Export()
	var export struct {
		Records  []Record
		Archived int    `json:"archived_records"`
		Anchor   string `json:"anchor_hash"`
	}
	if err := json.Unmarshal(data, &export); err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(archive, []byte("\n"))
	var last Record
	json.Unmarshal(lines[export.Archived-1], &last)
	if export.Records[0].Index != export.Archived || export.Anchor != last.Hash || export.Records[0].PreviousHash != last.Hash {
		t.Fatal("the export does not connect to the archive")
	}
}

func TestVerifyArchiveDetectsTampering(t *testing.T) {
	c := bounded(t, Limits{ArchiveDir: t.TempDir()})
	for i := range 4 {
		c.Record(testEnv(fmt.Sprint("tool", i), envelope.DecisionBlock))
	}
	good := archiveOf(t, c)
	lines := bytes.SplitAfter(good, []byte("\n"))
	for name, bad := range map[string][]byte{
		"changed decision": bytes.Replace(good, []byte(`"block"`), []byte(`"allow"`), 1),
		"removed record":   append(append([]byte{}, lines[0]...), bytes.Join(lines[2:], nil)...),
		"removed first":    bytes.Join(lines[1:], nil),
		"swapped records":  bytes.Join([][]byte{lines[0], lines[2], lines[1], lines[3]}, nil),
		"cut line":         good[:len(good)-20],
	} {
		if result, err := VerifyArchive(bytes.NewReader(bad)); err != nil || result.Valid {
			t.Errorf("%s: %+v, %v", name, result, err)
		}
	}
}

func TestFailingArchiveRefusesTheRecord(t *testing.T) {
	c := bounded(t, Limits{ArchiveDir: t.TempDir()})
	c.Record(testEnv("ok", envelope.DecisionAllow))
	c.archive.file.Close()
	if _, err := c.Record(testEnv("lost", envelope.DecisionAllow)); err == nil {
		t.Fatal("a record that is not in the archive must not be acknowledged")
	}
	if c.Count() != 1 || c.Manifest().RefusedRecords != 1 || c.Ready() == nil {
		t.Fatalf("count %d, manifest %+v", c.Count(), c.Manifest())
	}
	if _, err := NewBoundedChain("s", "", Limits{ArchiveDir: filepath.Join(c.archive.path(), "x")}); err == nil {
		t.Fatal("an unusable directory must be reported at startup")
	}
}

func TestConcurrentRecordsAndReads(t *testing.T) {
	const writers, each = 16, 50
	c := bounded(t, Limits{MaxRecords: 25, ArchiveDir: t.TempDir()})
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				if _, err := c.Record(testEnv(fmt.Sprintf("%d-%d", w, i), envelope.DecisionAllow)); err != nil {
					t.Error(err)
				}
				if i%10 == 0 {
					if m := c.Manifest(); !m.ChainValid {
						t.Error("a reader saw an inconsistent chain")
					}
					if _, err := c.Export(); err != nil {
						t.Error(err)
					}
				}
			}
		}()
	}
	wg.Wait()
	result, err := VerifyArchive(bytes.NewReader(archiveOf(t, c)))
	if err != nil || !result.Valid || result.TotalRecords != writers*each || c.Count() != writers*each || len(c.Records()) != 25 {
		t.Fatalf("%+v, %v, count %d, in memory %d", result, err, c.Count(), len(c.Records()))
	}
}

func TestRecordsCannotBeChangedThroughTheEnvelope(t *testing.T) {
	c := bounded(t, Limits{})
	env := testEnv("t", envelope.DecisionBlock)
	env.Parameters = map[string]any{"nested": map[string]any{"a": "1"}}
	c.Record(env)
	env.PolicyDecision = envelope.DecisionAllow
	env.Parameters["nested"].(map[string]any)["a"] = "2"
	if !c.Verify().Valid || c.Records()[0].Envelope.PolicyDecision != envelope.DecisionBlock {
		t.Fatal("changing the caller's envelope changed the evidence")
	}
}

func TestSecretsAreNotRecorded(t *testing.T) {
	c := bounded(t, Limits{ArchiveDir: t.TempDir()})
	env := testEnv("deploy", envelope.DecisionAllow)
	secrets := []string{"hunter2", "k-123", "abc.def.ghijkl", "ghp_abcdefghijklmnopqrstuvwxyz0123456789", "AKIAABCDEFGHIJKLMNOP", "MIIEowIBAAKC"}
	env.Parameters = map[string]any{
		"password": secrets[0], "repo": "acme/site", "max_tokens": 5,
		"config":  map[string]any{"API-Key": secrets[1], "region": "eu"},
		"headers": []any{"Authorization: Bearer " + secrets[2]},
		"body":    "use " + secrets[3] + " and " + secrets[4],
		"file":    "-----BEGIN RSA PRIVATE KEY-----\n" + secrets[5] + "\n-----END RSA PRIVATE KEY-----",
	}
	c.Record(env)
	export, _ := c.Export()
	for _, secret := range secrets {
		if bytes.Contains(export, []byte(secret)) || bytes.Contains(archiveOf(t, c), []byte(secret)) {
			t.Errorf("%q is in the evidence", secret)
		}
	}
	for _, kept := range []string{"acme/site", `"region": "eu"`, `"max_tokens": 5`} {
		if !bytes.Contains(export, []byte(kept)) {
			t.Errorf("%s should have been kept: %s", kept, export)
		}
	}
	if env.Parameters["password"] != secrets[0] {
		t.Error("the call itself must not be changed")
	}
	if !c.Verify().Valid {
		t.Error("a redacted record must verify as exported")
	}
}

func TestLedgerSeparatesTenants(t *testing.T) {
	l, err := NewLedger("main", []string{"a", "b"}, Limits{MaxRecords: 2})
	if err != nil {
		t.Fatal(err)
	}
	record := func(tenant string) error {
		env := testEnv("t", envelope.DecisionAllow)
		env.Actor.TenantID = tenant
		_, err := l.Record(env)
		return err
	}
	for range 5 { // anonymous and unknown callers fill only their own chain
		record("")
		record("made-up")
	}
	if !errors.Is(record(""), ErrCapacity) {
		t.Fatal("the chain without a tenant must be bounded")
	}
	if err := record("a"); err != nil {
		t.Fatalf("others used up the capacity of tenant a: %v", err)
	}
	api := NewAdminAdapter(l)
	for caller, want := range map[authz.Caller]int{
		{}: 0, {TenantID: "a", Role: "admin"}: 1, {TenantID: "a", Global: true}: 3,
	} {
		if got := len(api.ListSessions(caller).([]SessionManifest)); got != want {
			t.Errorf("%+v sees %d sessions, want %d", caller, got, want)
		}
	}
	if _, err := api.ExportSession(authz.Caller{TenantID: "b", Role: "admin"}, "main.a"); err == nil {
		t.Error("tenant b exported the evidence of tenant a")
	}
}
