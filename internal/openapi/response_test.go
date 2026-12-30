package openapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/baidubce/bce-cli/internal/config"
	"github.com/baidubce/bce-cli/internal/meta"
)

func TestResponseOutput(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body, want string
	}{
		{"invalid object", 200, `{"success"}`, `{"success"}`},
		{"text", 200, " success\r\n", " success\r\n"},
		{"incomplete JSON", 200, `{"a":`, `{"a":`},
		{"trailing data", 200, "{} extra", "{} extra"},
		{"object", 200, `{"ok":true}`, "{\n  \"ok\": true\n}\n"},
		{"array", 200, "[1]", "[\n  1\n]\n"},
		{"string", 200, `"success"`, "\"success\"\n"},
		{"empty", 200, "", ""},
		{"no content", 204, "", ""},
		{"bad request", 400, "bad request", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			inv := Invoker{
				profile: &config.Profile{Mode: config.ModeAK, AccessKeyId: "test", SecretAccessKey: "test"},
				api:     &meta.Api{Method: "GET", URI: "/"},
				scheme:  "http", endpoint: server.Listener.Addr().String(),
				overrides: &config.FlagOverrides{},
			}
			result, err := inv.Call()
			if tc.status >= 400 {
				if err == nil {
					t.Fatal("expected HTTP error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.body == "" {
				if result != nil {
					t.Fatalf("unexpected result: %v", result)
				}
				return
			}
			f, err := os.CreateTemp(t.TempDir(), "stdout")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			old := os.Stdout
			defer func() { os.Stdout = old }()
			os.Stdout = f
			if err := Print(result, OutputOptions{Format: FormatJSON, NoColor: true}); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(f.Name())
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRawResponseRejectsStructuredOutput(t *testing.T) {
	for _, opts := range []OutputOptions{{Query: "id"}, {Format: FormatTable}} {
		if err := Print(decodeResponse([]byte("success")), opts); err == nil {
			t.Errorf("expected error for %+v", opts)
		}
	}
}

func TestPagerRejectsRawResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "success")
	}))
	defer server.Close()
	profile := &config.Profile{Mode: config.ModeAK, AccessKeyId: "test", SecretAccessKey: "test"}
	ov := &config.FlagOverrides{Scheme: "http", Endpoint: server.Listener.Addr().String(), Pager: true}
	_, err := autoPaginate(profile, &meta.Api{Method: "GET", URI: "/"}, &meta.PaginatorSpec{}, nil, ov, &meta.Product{})
	if err == nil || err.Error() != "--pager requires a JSON object response" {
		t.Fatalf("unexpected pager error: %v", err)
	}
}
