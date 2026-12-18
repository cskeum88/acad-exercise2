package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// testSchemaURL returns TEST_DATABASE_URL bound to a fresh schema that is
// dropped after the test, so run can migrate and seed it like a new server.
func testSchemaURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run `make test`")
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	schema := "t_" + hex.EncodeToString(b)
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		pool.Close()
	})
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	return url + sep + "search_path=" + schema
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// The development server serves the user side and the admin listener on
// two ports, seeds the demo administrator, and stops both together.
func TestRunServesTwoListeners(t *testing.T) {
	dbURL := testSchemaURL(t)
	pub, adm := freeAddr(t), freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), envOf(map[string]string{
			"DATABASE_URL": dbURL, "HOLIDAYS_FILE": "../../config/holidays.json", "LEGAL_DOCUMENTS_FILE": "../../config/legal-documents.json",
			"LISTEN_ADDR": pub, "ADMIN_LISTEN_ADDR": adm,
		}))
	}()

	deadline := time.Now().Add(20 * time.Second)
	for {
		if c, err := net.Dial("tcp", adm); err == nil {
			_ = c.Close()
			break
		}
		select {
		case err := <-done:
			t.Fatalf("run stopped: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("admin listener did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}

	if st, body := get(t, "http://"+adm+"/admin/api/v1/me"); st != http.StatusUnauthorized || !strings.Contains(body, "UNAUTHENTICATED") {
		t.Errorf("admin listener /admin/api/v1/me: %d %s", st, body)
	}
	if st, _ := get(t, "http://"+pub+"/admin/api/v1/me"); st != http.StatusNotFound {
		t.Errorf("public listener /admin/api/v1/me: %d, want 404", st)
	}
	if st, body := get(t, "http://"+pub+"/api/v1/bikes"); st != http.StatusOK || !strings.Contains(body, "B001") {
		t.Errorf("public listener bikes: %d %s", st, body)
	}
	// The demo administrator logs in with the demo password alone: development
	// uses the mock authenticator app by default.
	res, err := http.Post("http://"+adm+"/admin/api/v1/login", "application/json",
		strings.NewReader(`{"adminId":"admin","password":"`+devDemoPassword+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("demo admin login: %d, want 200", res.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run after shutdown: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not stop")
	}
	for _, a := range []string{pub, adm} {
		if c, err := net.Dial("tcp", a); err == nil {
			_ = c.Close()
			t.Errorf("%s still accepts connections after shutdown", a)
		}
	}
}

// A taken admin port stops the start and releases the public port.
func TestRunStopsWhenTheAdminPortIsTaken(t *testing.T) {
	dbURL := testSchemaURL(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	pub := freeAddr(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err = run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), envOf(map[string]string{
		"DATABASE_URL": dbURL, "HOLIDAYS_FILE": "../../config/holidays.json", "LEGAL_DOCUMENTS_FILE": "../../config/legal-documents.json",
		"LISTEN_ADDR": pub, "ADMIN_LISTEN_ADDR": busy.Addr().String(),
	}))
	if err == nil || !strings.Contains(err.Error(), busy.Addr().String()) {
		t.Fatalf("want a listen error for the admin port, got %v", err)
	}
	ln, err := net.Listen("tcp", pub)
	if err != nil {
		t.Fatalf("public port not released: %v", err)
	}
	_ = ln.Close()
}
