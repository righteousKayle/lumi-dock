package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

func invoke(t *testing.T, want int, args ...string) (string, string) {
	t.Helper()
	var out, diag bytes.Buffer
	got := run(context.Background(), args, strings.NewReader(""), &out, &diag)
	if got != want || (want != 0 && !json.Valid(diag.Bytes())) || (out.Len() > 0 && !json.Valid(out.Bytes())) {
		t.Fatalf("%v: exit=%d, stdout=%s, stderr=%s", args, got, out.String(), diag.String())
	}
	return out.String(), diag.String()
}

func TestInvalidArguments(t *testing.T) {
	t.Setenv("LUMI_CA", "")
	t.Setenv("LUMI_HUB", "http://127.0.0.1:1")
	t.Setenv("LUMI_AGENT", "http://127.0.0.1:1")
	for _, args := range [][]string{
		{"stop"}, {"stop", "--session", "../other"}, {"stop", "--session", "s", "--track-id", ""},
		{"mark", "--session", "s", "--label", " "}, {"start", "--track", "a:x", "--track", "a:x"},
		{"start", "--track", "x"}, {"preview", "--track", "a:x"}, {"local-stop", "--agent", "http://192.0.2.1"},
		{"sessions", "--hub", "http://example.com"}, {"devices", "--hub", "https://a:b@localhost"},
		{"pair", "--hub", "https://localhost", "--code", "123456"},
	} {
		invoke(t, 2, args...)
	}
}

func TestPartialStart(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/sessions/preflight", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ready":true,"tracks":[{"deviceId":"a","sourceId":"x","ready":true},{"deviceId":"b","sourceId":"x","ready":true}]}`)
	})
	mux.HandleFunc("POST /api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"sessionId":"sess1","tracks":[{"recordingStatus":"recording"},{"recordingStatus":"failed"}]}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	out, diag := invoke(t, 3, "start", "--hub", srv.URL, "--track", "a:x", "--track", "b:x")
	if !strings.Contains(out, `"sessionId":"sess1"`) || !strings.Contains(diag, "start_incomplete") {
		t.Fatal(out, diag)
	}
}

func TestTimeoutAndUnsubscribe(t *testing.T) {
	var unsub atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/previews/subscribe", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") })
	mux.HandleFunc("POST /api/v1/previews/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		unsub.Store(true)
		fmt.Fprint(w, "{}")
	})
	mux.HandleFunc("GET /api/v1/previews/a/x/latest.jpg", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /api/v1/sessions/s", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"session":{"sessionId":"s","status":"archiving"}}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	invoke(t, 4, "preview", "--hub", srv.URL, "--track", "a:x", "--out", t.TempDir()+"/test.jpg", "--timeout", "150ms")
	if !unsub.Load() {
		t.Fatal("preview still subscribed")
	}
	out, _ := invoke(t, 4, "wait", "--session", "s", "--hub", srv.URL, "--timeout", "150ms")
	if !strings.Contains(out, "archiving") {
		t.Fatal(out)
	}
}

func TestLoginAndTokenScope(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(name, dir)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/request", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"clientId":"cli_1","approvalCode":"123456"}`)
	})
	mux.HandleFunc("GET /api/v1/auth/poll", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("clientId") != "cli_1" {
			t.Error("wrong client")
		}
		fmt.Fprint(w, `{"status":"approved","token":"test-secret"}`)
	})
	mux.HandleFunc("GET /api/v1/devices", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Error("missing saved bearer")
		}
		fmt.Fprint(w, "[]")
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	const hub = "https://example.test:8443"
	c, err := newClient(hub, "", false, true)
	if err != nil {
		t.Fatal(err)
	}
	c.http = srv.Client()
	c.base = srv.URL + "/api/v1"
	var diag bytes.Buffer
	result, err := c.login(t.Context(), "demo", &diag)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diag.String(), "123456") || strings.Contains(fmt.Sprint(result, diag.String()), "test-secret") {
		t.Fatal("login output")
	}
	if _, err := os.Stat(c.tokenPath); err != nil {
		t.Fatal(err)
	}
	saved, err := newClient(hub, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	saved.http = c.http
	saved.base = c.base
	if _, err := saved.raw(t.Context(), "/devices", nil); err != nil {
		t.Fatal(err)
	}
	other, err := newClient("https://example.test:9443", "", false, false)
	if err != nil || other.token != "" {
		t.Fatal("credentials not isolated by Hub URL")
	}
}
