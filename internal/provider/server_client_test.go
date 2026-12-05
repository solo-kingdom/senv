package provider

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestServerClientRefusesRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	client := newServerClient(redirector.URL, "secret-bearer-token")
	_, err := client.GetMetadata(context.Background(), "main")
	if err == nil {
		t.Fatal("expected redirect to be rejected, got nil error")
	}
	if !strings.Contains(err.Error(), "重定向") {
		t.Fatalf("unexpected error: %v", err)
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target received %d request(s), want 0 (Bearer token leak)", hits)
	}
}

func TestDecodeBoundedJSONRejectsOversizedBody(t *testing.T) {
	payload := []byte(`{"blob":"` + strings.Repeat("a", 128) + `"}`)
	var out struct {
		Blob string `json:"blob"`
	}
	if err := decodeBoundedJSON(bytes.NewReader(payload), 64, &out); err == nil {
		t.Fatal("expected oversized response to fail")
	}
	if err := decodeBoundedJSON(bytes.NewReader(payload), int64(len(payload)), &out); err != nil {
		t.Fatalf("exact-size response failed: %v", err)
	}
}

func TestServerClient404Classification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/vaults/missing-vault/metadata":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"vault not found"}`))
		case "/v1/vaults/missing-meta/metadata":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"vault metadata not found"}`))
		case "/v1/vaults/route-err/metadata":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"route not found"}`))
		case "/v1/vaults/caddy-block/metadata":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("Not Found"))
		case "/v1/vaults/html-404/metadata":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<html><body>404 Not Found</body></html>"))
		case "/v1/vaults/empty-404/metadata":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/vaults/old/entries/lookup":
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newServerClient(srv.URL, "tok")
	ctx := context.Background()

	for _, vault := range []string{"missing-vault", "missing-meta"} {
		if _, err := c.GetMetadata(ctx, vault); !errors.Is(err, ErrVaultNotFound) {
			t.Fatalf("GetMetadata(%s) err = %v, want ErrVaultNotFound", vault, err)
		}
	}

	if _, err := c.GetMetadata(ctx, "route-err"); err == nil || errors.Is(err, ErrVaultNotFound) || !strings.Contains(err.Error(), "route not found") {
		t.Fatalf("GetMetadata(route-err) err = %v, want non-vault 404 error", err)
	}

	for _, vault := range []string{"caddy-block", "html-404", "empty-404"} {
		_, err := c.GetMetadata(ctx, vault)
		if err == nil || errors.Is(err, ErrVaultNotFound) {
			t.Fatalf("GetMetadata(%s) err = %v, must not map to ErrVaultNotFound", vault, err)
		}
		if !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "网关/白名单") {
			t.Fatalf("GetMetadata(%s) err = %v, want 404 proxy/gateway hint", vault, err)
		}
	}

	if _, _, err := c.Lookup(ctx, "old", []EntryKey{{Kind: KindEnv, Grp: "default", Key: "A"}}, false); !errors.Is(err, ErrLookupUnsupported) {
		t.Fatalf("Lookup(old) err = %v, want ErrLookupUnsupported", err)
	}
}
