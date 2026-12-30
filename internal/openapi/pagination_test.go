package openapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/baidubce/bce-cli/internal/config"
	"github.com/baidubce/bce-cli/internal/meta"
)

func TestAutoPaginatePreservesEmptyArray(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"clusters":[],"isTruncated":false}`)
	}))
	defer server.Close()

	profile := &config.Profile{AccessKeyId: "test", SecretAccessKey: "test"}
	api := &meta.Api{Method: "GET", URI: "/clusters"}
	ov := &config.FlagOverrides{Endpoint: server.Listener.Addr().String(), Scheme: "http", Pager: true}
	product := &meta.Product{Protocol: "HTTP"}
	for _, key := range []string{"clusters", ""} {
		pg := &meta.PaginatorSpec{InputToken: "marker", OutputToken: "nextMarker", TruncationKey: "isTruncated", ResultKey: key}
		result, err := autoPaginate(profile, api, pg, nil, ov, product)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != `{"clusters":[]}` {
			t.Errorf("result key %q: got %s, want an empty clusters array without pagination fields", key, got)
		}
	}
}
