package openapi

import (
	"strings"
	"testing"

	"github.com/baidubce/bce-cli/internal/config"
	"github.com/baidubce/bce-cli/internal/meta"
)

func TestResolveScheme(t *testing.T) {
	cases := []struct {
		name     string
		protocol string
		override string
		want     string
		wantErr  bool
	}{
		{"https supported, no override defaults https", "HTTP|HTTPS", "", "https", false},
		{"https supported, https override", "HTTP|HTTPS", "https", "https", false},
		{"https supported, http override", "HTTP|HTTPS", "http", "http", false},
		{"http only, no override", "HTTP", "", "http", false},
		{"http only, http override", "HTTP", "http", "http", false},
		{"http only, https override rejected", "HTTP", "https", "", true},
		{"empty protocol, no override defaults https", "", "", "https", false},
		{"empty protocol, http override", "", "http", "http", false},
		{"invalid override", "HTTP|HTTPS", "ftp", "", true},
		{"mixed case and spaces", " http | Https ", "http", "http", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := resolveScheme(&meta.Product{Code: "vpc", Protocol: c.protocol}, c.override)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error, got scheme %q", got)
				}
				return
			}
			if err != nil || got != c.want {
				t.Errorf("got %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestEndpointWithScheme(t *testing.T) {
	if got := endpointWithScheme("https", "bcc.bj.baidubce.com"); got != "https://bcc.bj.baidubce.com" {
		t.Errorf("https: got %q", got)
	}
	if got := endpointWithScheme("http", "bcc.bj.baidubce.com"); got != "http://bcc.bj.baidubce.com" {
		t.Errorf("http: got %q", got)
	}
}

func TestCoerceValue(t *testing.T) {
	cases := []struct {
		name string
		typ  string
		val  string
		want interface{}
	}{
		{"double", "Double", "1.5", 1.5},
		{"double negative", "double", "-0.25", -0.25},
		{"double scientific", "Double", "1e3", 1000.0},
		{"float", "Float", "3.14", 3.14},
		{"double invalid stays string", "Double", "abc", "abc"},
		{"integer", "Integer", "42", int64(42)},
		{"boolean", "Boolean", "true", true},
		{"string untouched", "String", "1.5", "1.5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := coerceValue(meta.Parameter{Type: c.typ}, c.val)
			if got != c.want {
				t.Errorf("got %#v, want %#v", got, c.want)
			}
		})
	}
}

func TestResolveEndpointMissingRegion(t *testing.T) {
	product := &meta.Product{Code: "VPC", Endpoint: map[string]string{
		"gz": "bcc.gz.baidubce.com",
		"bj": "bcc.bj.baidubce.com",
	}}
	_, err := resolveEndpoint(&config.Profile{}, &config.FlagOverrides{}, product, "")
	if err == nil {
		t.Fatal("expected error when region is not set")
	}
	for _, want := range []string{"region is required", "supported: bj, gz", "BCE_REGION"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}

	ep, err := resolveEndpoint(&config.Profile{Region: "gz"}, &config.FlagOverrides{}, product, "")
	if err != nil || ep != "bcc.gz.baidubce.com" {
		t.Errorf("got %q, %v", ep, err)
	}

	if _, err := resolveEndpoint(&config.Profile{Region: "su"}, &config.FlagOverrides{}, product, ""); err == nil ||
		!strings.Contains(err.Error(), `region "su" is not supported`) {
		t.Errorf("expected unsupported-region error, got %v", err)
	}
}

func TestResolveEndpointGlobal(t *testing.T) {
	product := &meta.Product{Code: "PRIVATEZONE", Endpoint: map[string]string{
		"global": "privatezone.baidubce.com",
	}}

	// A global endpoint is used only when global is explicitly selected.
	ep, err := resolveEndpoint(&config.Profile{}, &config.FlagOverrides{Region: "global"}, product, "")
	if err != nil || ep != "privatezone.baidubce.com" {
		t.Errorf("explicit global: got %q, %v", ep, err)
	}

	for _, c := range []struct {
		name    string
		profile *config.Profile
		ov      *config.FlagOverrides
	}{
		{"profile region", &config.Profile{Region: "bj"}, &config.FlagOverrides{}},
		{"no region", &config.Profile{}, &config.FlagOverrides{}},
		{"explicit non-global region", &config.Profile{Region: "bj"}, &config.FlagOverrides{Region: "gz"}},
	} {
		if _, err := resolveEndpoint(c.profile, c.ov, product, ""); err == nil {
			t.Errorf("%s: expected region error", c.name)
		}
	}

	// A mixed product keeps using a dedicated regional endpoint when one exists.
	product.Endpoint["bj"] = "privatezone.bj.baidubce.com"
	if ep, err := resolveEndpoint(&config.Profile{Region: "bj"}, &config.FlagOverrides{}, product, ""); err != nil || ep != "privatezone.bj.baidubce.com" {
		t.Errorf("mixed product: got %q, %v", ep, err)
	}
	if _, err := resolveEndpoint(&config.Profile{Region: "gz"}, &config.FlagOverrides{}, product, ""); err == nil {
		t.Error("mixed product fallback: expected region error")
	}
}
