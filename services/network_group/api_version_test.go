package network_group

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.clever-cloud.dev/client"
	"go.clever-cloud.dev/sdk/internal/apiversion"
	"go.opentelemetry.io/otel/trace/noop"
)

// An operation that reads the API version header gets the date the SDK was
// generated against, so its behaviour does not change under the SDK's feet.
func TestVersionedOperationSendsTheAPIVersion(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Clever-API-Version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	c := client.New(client.WithEndpoint(server.URL))
	if res := ListNetworkGroups(t.Context(), c, noop.NewTracerProvider().Tracer(""), "orga_1"); res.HasError() {
		t.Fatal(res.Error())
	}

	if got != apiversion.Date {
		t.Errorf("Clever-API-Version = %q, want %q", got, apiversion.Date)
	}
}
