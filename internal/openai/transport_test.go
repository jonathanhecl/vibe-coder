package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jonathanhecl/vibe-coder/internal/llm"
)

func TestDefaultTransportBoundsTimeouts(t *testing.T) {
	cli := New("http://127.0.0.1:8080/v1")
	tr, ok := cli.http.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("expected *http.Transport, got %T", cli.http.Transport)
	}
	if tr.TLSHandshakeTimeout != 10*time.Second {
		t.Errorf("TLSHandshakeTimeout = %v, want 10s", tr.TLSHandshakeTimeout)
	}
	if tr.ResponseHeaderTimeout != 60*time.Second {
		t.Errorf("ResponseHeaderTimeout = %v, want 60s", tr.ResponseHeaderTimeout)
	}
	if tr.DialContext == nil {
		t.Error("expected non-nil DialContext with dial timeout")
	}
}

func TestTransportHeaderTimeoutAbortsStalledServer(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	hc := &http.Client{Transport: transportWithHeaderTimeout(80 * time.Millisecond)}
	cli := New(srv.URL, WithHTTPClient(hc))
	_, err := cli.Version(context.Background())
	if err == nil {
		t.Fatal("expected header timeout error, got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "timeout") {
		t.Errorf("expected timeout error, got %v", err)
	}
}

func TestDetectModelCapabilitiesDoesNotFabricateToolsOrThinking(t *testing.T) {
	t.Run("unknown metadata stays unconfirmed", func(t *testing.T) {
		caps, known := detectModelCapabilities(modelData{ID: "my-local-model"})
		if known {
			t.Errorf("expected known=false, got true")
		}
		if len(caps) != 0 {
			t.Errorf("expected no fabricated capabilities, got %v", caps)
		}
		m := llm.Model{Name: "my-local-model", Capabilities: caps, CapabilitiesKnown: known}
		if m.ToolsSupportKnown || m.ThinkingSupportKnown {
			t.Errorf("unsupported tool/thinking knowledge must stay unknown, got %+v", m)
		}
	})

	t.Run("vision keyword does not fabricate tools or thinking", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qwen-vl-max"}]}`))
		}))
		defer srv.Close()

		cli := New(srv.URL, WithHTTPClient(srv.Client()))
		m, err := cli.Show(context.Background(), "qwen-vl-max")
		if err != nil {
			t.Fatalf("Show failed: %v", err)
		}
		if !m.SupportsVision() || !m.CapabilitiesKnown {
			t.Errorf("expected vision supported and known, got %+v", m)
		}
		if m.SupportsTools() {
			t.Errorf("must not claim unverified tools support, got %+v", m)
		}
		if m.SupportsThinking() {
			t.Errorf("must not claim unverified thinking support, got %+v", m)
		}
	})

	t.Run("explicitly declared capabilities are preserved", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"custom-coder","capabilities":["tools","thinking"]}]}`))
		}))
		defer srv.Close()

		cli := New(srv.URL, WithHTTPClient(srv.Client()))
		models, err := cli.Tags(context.Background())
		if err != nil {
			t.Fatalf("Tags failed: %v", err)
		}
		if len(models) != 1 {
			t.Fatalf("got %d models, want 1", len(models))
		}
		if !models[0].CapabilitiesKnown || !models[0].SupportsTools() || !models[0].SupportsThinking() {
			t.Errorf("expected declared tools and thinking, got %+v", models[0])
		}
		if !models[0].ToolsSupportKnown || !models[0].ThinkingSupportKnown {
			t.Errorf("explicit declarations must be known, got %+v", models[0])
		}
		if models[0].SupportsVision() {
			t.Errorf("did not expect vision, got %+v", models[0])
		}
	})
}
