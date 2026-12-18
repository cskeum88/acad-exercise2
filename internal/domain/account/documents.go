package account

// 약관·개인정보 동의 (8-3단계, F16): 게시할 문서는 코드 밖의 파일(LEGAL_DOCUMENTS_FILE, 기본
// config/legal-documents.json)이고 앱을 켤 때 읽는다. 내용을 바꾸려면 새 판(version)을 주고 앱을 다시 켠다.
// 게시한 판과 동의 기록은 DB에 더하기만 하므로, 누가 언제 어느 내용에 동의했는지 나중에도 보일 수 있다.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"campusmobility/internal/shared/store"
)

// ErrDocumentChanged refuses a consent to a document version that is not the
// one published now.
var ErrDocumentChanged = errors.New("document version is not the published one")

// DocumentRef names one version of a published document.
type DocumentRef struct {
	Kind    string
	Version string
}

// Document is one version of a published document.
type Document struct {
	DocumentRef
	Title           string
	Body            []string // paragraphs
	ConsentRequired bool     // agree before reserving
	Draft           bool     // not reviewed yet; a production server refuses it
}

// documentKind is a document every file must have, exactly once.
type documentKind struct {
	name    string
	consent bool // a person agrees to it before reserving; otherwise it is only shown
}

var documentKinds = []documentKind{
	{"terms", true},           // 이용약관
	{"privacy_consent", true}, // 개인정보 수집·이용 동의
	{"privacy_policy", false}, // 개인정보 처리방침
	{"business", false},       // 사업자 정보
}

// paragraphBreak joins the paragraphs in legal_documents.body. No paragraph
// contains it (ParseDocuments), so two different bodies are never stored alike.
const paragraphBreak = "\n\n"

// htmlTag finds the start of an HTML tag or comment. "3 < 5" is plain text.
var htmlTag = regexp.MustCompile(`<[/!?A-Za-z]`)

// ParseDocuments reads a document file:
//
//	{"documents": [{"kind": "terms", "version": "2027-03-01", "title": "이용약관",
//	  "consentRequired": true, "draft": false, "body": ["문단", "문단"]}]}
//
// A file with any mistake is refused as a whole, with every mistake named: a
// missing document or a lost consentRequired would otherwise let people
// reserve without the consent the service must be able to prove.
func ParseDocuments(raw []byte) ([]Document, error) {
	var f struct {
		Documents []struct {
			Kind            string   `json:"kind"`
			Version         string   `json:"version"`
			Title           string   `json:"title"`
			Body            []string `json:"body"`
			ConsentRequired *bool    `json:"consentRequired"` // nil: not written, never guessed
			Draft           *bool    `json:"draft"`
		} `json:"documents"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("not a document list: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("not a document list: something follows the closing brace")
	}

	var problems []string
	seen := map[string]bool{}
	docs := make([]Document, 0, len(f.Documents))
	for i, d := range f.Documents {
		bad := func(format string, args ...any) {
			problems = append(problems, fmt.Sprintf("documents[%d] %s: ", i, d.Kind)+fmt.Sprintf(format, args...))
		}
		known := slices.IndexFunc(documentKinds, func(k documentKind) bool { return k.name == d.Kind })
		switch {
		case known < 0:
			bad("unknown kind %q", d.Kind)
		case seen[d.Kind]:
			bad("is listed twice")
		case d.ConsentRequired != nil && *d.ConsentRequired != documentKinds[known].consent:
			bad("consentRequired must be %t", documentKinds[known].consent)
		}
		seen[d.Kind] = true
		if d.ConsentRequired == nil {
			bad("consentRequired is missing")
		}
		if d.Draft == nil {
			bad("draft is missing")
		}
		for _, p := range textProblems(d.Version) {
			bad("version %s", p)
		}
		for _, p := range textProblems(d.Title) {
			bad("title %s", p)
		}
		if len(d.Body) == 0 {
			bad("body has no paragraph")
		}
		for n, paragraph := range d.Body {
			for _, p := range textProblems(paragraph) {
				bad("body[%d] %s", n, p)
			}
			if strings.Contains(strings.TrimSpace(paragraph), paragraphBreak) {
				bad("body[%d] has an empty line in it: make it two paragraphs", n)
			}
		}
		docs = append(docs, Document{
			DocumentRef: DocumentRef{Kind: d.Kind, Version: d.Version}, Title: d.Title, Body: d.Body,
			ConsentRequired: d.ConsentRequired != nil && *d.ConsentRequired, Draft: d.Draft != nil && *d.Draft,
		})
	}
	for _, k := range documentKinds {
		if !seen[k.name] {
			problems = append(problems, fmt.Sprintf("documents: %s is missing", k.name))
		}
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	return docs, nil
}

// textProblems says what is wrong with a text people will read.
func textProblems(s string) []string {
	var p []string
	switch trimmed := strings.TrimSpace(s); {
	case trimmed == "":
		p = append(p, "is blank")
	case trimmed != s:
		p = append(p, "starts or ends with a space or a line break")
	}
	if strings.ContainsRune(s, 0) { // PostgreSQL text cannot hold it
		p = append(p, "has a NUL character")
	}
	if htmlTag.MatchString(s) {
		p = append(p, "has an HTML tag: plain text only")
	}
	return p
}

// Publish makes docs the documents published now. It is called once, before
// the app serves. Versions not seen before are added with the time of the
// clock. A version that is already stored with another title, body,
// consentRequired or draft is refused and nothing is stored: people agreed to
// the stored text, and a changed text needs a new version.
func (s *Service) Publish(ctx context.Context, docs []Document) error {
	now := s.clock.Now()
	// Always in the same order, so two servers starting at once wait for each
	// other instead of deadlocking.
	ordered := slices.Clone(docs)
	slices.SortFunc(ordered, func(a, b Document) int { return strings.Compare(a.Kind, b.Kind) })
	err := store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		var problems []string
		for _, d := range ordered {
			body := strings.Join(d.Body, paragraphBreak)
			added, err := q.InsertLegalDocument(ctx, store.InsertLegalDocumentParams{
				Kind: d.Kind, Version: d.Version, Title: d.Title, Body: body,
				ConsentRequired: d.ConsentRequired, Draft: d.Draft, PublishedAt: now,
			})
			if err != nil {
				return fmt.Errorf("insert document %s: %w", d.Kind, err)
			}
			if added == 1 {
				continue
			}
			old, err := q.GetLegalDocument(ctx, store.GetLegalDocumentParams{Kind: d.Kind, Version: d.Version})
			if err != nil {
				return fmt.Errorf("get document %s: %w", d.Kind, err)
			}
			var changed []string
			if old.Title != d.Title {
				changed = append(changed, "title")
			}
			if old.Body != body {
				changed = append(changed, "body")
			}
			if old.ConsentRequired != d.ConsentRequired {
				changed = append(changed, "consentRequired")
			}
			if old.Draft != d.Draft {
				changed = append(changed, "draft")
			}
			if len(changed) > 0 {
				problems = append(problems, fmt.Sprintf("%s version %q was already published with another %s: give the changed document a new version",
					d.Kind, d.Version, strings.Join(changed, ", ")))
			}
		}
		if len(problems) > 0 {
			return errors.New(strings.Join(problems, "; "))
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.docs = slices.Clone(docs)
	return nil
}

// Documents returns the documents published now, in the file's order.
func (s *Service) Documents() []Document { return s.docs }

// ConsentsNeeded returns the kinds whose published version the person has not
// agreed to yet, in the file's order. Agreeing to an older version does not
// count. Without published documents nothing is needed.
func (s *Service) ConsentsNeeded(ctx context.Context, personID string) ([]string, error) {
	rows, err := s.q.ListConsents(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("list consents: %w", err)
	}
	agreed := make(map[DocumentRef]bool, len(rows))
	for _, r := range rows {
		agreed[DocumentRef{Kind: r.Kind, Version: r.Version}] = true
	}
	var needed []string
	for _, d := range s.docs {
		if d.ConsentRequired && !agreed[d.DocumentRef] {
			needed = append(needed, d.Kind)
		}
	}
	return needed, nil
}

// GiveConsents records that the person agreed to the document versions now
// and returns what is still needed. A version that is not published now, or a
// document nobody has to agree to, refuses all of them with
// ErrDocumentChanged. Agreeing again keeps the first time.
func (s *Service) GiveConsents(ctx context.Context, personID string, refs []DocumentRef) ([]string, error) {
	given := make(map[DocumentRef]bool, len(refs))
	for _, r := range refs {
		given[r] = true
	}
	// In the published order whatever order was sent, so a double tap with
	// another order does not deadlock.
	var accepted []DocumentRef
	for _, d := range s.docs {
		if d.ConsentRequired && given[d.DocumentRef] {
			accepted = append(accepted, d.DocumentRef)
		}
	}
	if len(accepted) != len(given) {
		return nil, ErrDocumentChanged
	}
	now := s.clock.Now()
	err := store.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		for _, r := range accepted {
			if err := q.InsertConsent(ctx, store.InsertConsentParams{
				PersonID: personID, Kind: r.Kind, Version: r.Version, AgreedAt: now,
			}); err != nil {
				return fmt.Errorf("insert consent %s: %w", r.Kind, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.ConsentsNeeded(ctx, personID)
}
