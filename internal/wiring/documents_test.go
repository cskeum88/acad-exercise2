package wiring

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"campusmobility/internal/testkit"
)

// 약관·개인정보 문서 파일 (LEGAL_DOCUMENTS_FILE): 틀린 파일, 판을 바꾸지 않고 고친 문서, 운영의 초안으로는 켜지지 않는다.

const shippedDocuments = "../../config/legal-documents.json"

// changedDocuments saves the shipped file after change and returns its path.
func changedDocuments(t *testing.T, change func(documents []map[string]any)) string {
	t.Helper()
	raw, err := os.ReadFile(shippedDocuments)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Documents []map[string]any `json:"documents"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	change(f.Documents)
	if raw, err = json.Marshal(f); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "legal-documents.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuildRefusesMissingOrWrongLegalDocuments(t *testing.T) {
	wrong := changedDocuments(t, func(d []map[string]any) { d[0]["title"] = " "; d[1]["consentRequired"] = false })
	for file, want := range map[string][]string{
		wrong: {wrong, "terms: title is blank", "privacy_consent: consentRequired must be true"},
		filepath.Join(t.TempDir(), "nofile.json"): {"nofile.json"},
	} {
		c := devConfig()
		c.LegalDocumentsFile = file
		// A nil pool would panic if Build got as far as the database.
		app, err := Build(context.Background(), nil, testkit.NewClock(), c, discard())
		if app != nil {
			t.Fatalf("app built with %s", file)
		}
		ps := problems(t, err)
		for _, w := range append(want, "LEGAL_DOCUMENTS_FILE") {
			if !hasProblem(ps, w) {
				t.Errorf("%s: %q, want %q named", file, ps, w)
			}
		}
	}
}

// 판은 그대로인데 내용이 바뀐 문서가 있으면 켜지지 않고, 새 판을 주면 켜진다.
func TestBuildRefusesATextChangedUnderItsVersion(t *testing.T) {
	pool := testkit.DB(t)
	build := func(file string) error {
		t.Helper()
		c := devConfig()
		c.LegalDocumentsFile = file
		app, err := Build(context.Background(), pool, testkit.NewClock(), c, discard())
		if (app == nil) != (err != nil) {
			t.Fatalf("app %v with error %v", app, err)
		}
		return err
	}
	if err := build(shippedDocuments); err != nil {
		t.Fatalf("the shipped documents: %v", err)
	}
	changed := changedDocuments(t, func(d []map[string]any) { d[0]["title"] = "새 약관" })
	ps := problems(t, build(changed))
	for _, want := range []string{"LEGAL_DOCUMENTS_FILE " + changed, "terms version", "new version"} {
		if len(ps) != 1 || !hasProblem(ps, want) {
			t.Errorf("%q, want one problem with %q", ps, want)
		}
	}
	if err := build(changedDocuments(t, func(d []map[string]any) { d[0]["title"] = "새 약관"; d[0]["version"] = "v2" })); err != nil {
		t.Errorf("the changed terms with a new version: %v", err)
	}
}

// 운영 서버는 검토받지 않은 초안으로 켜지지 않는다. 초안인 문서를 모두 알리고 DB를 건드리지 않는다.
func TestProductionRefusesDraftDocuments(t *testing.T) {
	useFakeRealAdapters(t)
	c := prodConfig()
	c.LegalDocumentsFile = changedDocuments(t, func(d []map[string]any) { d[2]["draft"] = false })
	if err := c.Check(); err != nil {
		t.Fatalf("the configuration must be right except for the drafts: %v", err)
	}
	// A nil pool would panic if Build got as far as the database.
	app, err := Build(context.Background(), nil, testkit.NewClock(), c, discard())
	if app != nil {
		t.Fatal("production built with drafts")
	}
	ps := problems(t, err)
	for _, kind := range []string{"terms", "privacy_consent", "business"} {
		if !hasProblem(ps, kind+` version "2026-12-15-초안" is a draft`) {
			t.Errorf("%q, want the draft %s named", ps, kind)
		}
	}
	if len(ps) != 3 || hasProblem(ps, "privacy_policy") || !strings.HasPrefix(ps[0], "LEGAL_DOCUMENTS_FILE "+c.LegalDocumentsFile) {
		t.Errorf("%q, want the three drafts of LEGAL_DOCUMENTS_FILE only", ps)
	}

	pool := testkit.DB(t)
	c.LegalDocumentsFile = changedDocuments(t, func(d []map[string]any) {
		for _, doc := range d {
			doc["draft"] = false
		}
	})
	if _, err := Build(context.Background(), pool, testkit.NewClock(), c, discard()); err != nil {
		t.Fatalf("production with reviewed documents: %v", err)
	}
	var published int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM legal_documents WHERE NOT draft`).Scan(&published); err != nil || published != 4 {
		t.Errorf("%d documents published (%v), want 4", published, err)
	}
}
