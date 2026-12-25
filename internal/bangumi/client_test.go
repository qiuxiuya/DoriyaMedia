package bangumi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The legacy uncollect endpoint reports failures inside an HTTP 200 JSON body
// (for example {"code":401,"error":"Unauthorized"}). DeleteCollection must
// surface those instead of treating the request as done, otherwise a failed
// unfavorite leaves the subject in 在看 with no retry.
func TestDeleteCollectionSurfacesLegacyBodyErrors(t *testing.T) {
	body := `{"request":"/collection/326","code":401,"error":"Unauthorized"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/collection/326" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := NewClient("test-token", srv.URL, srv.Client())
	err := c.DeleteCollection(context.Background(), 326)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("DeleteCollection error = %v, want APIError 401", err)
	}

	// A successful legacy response (HTTP 200 with code 200, or an empty body)
	// stays a success.
	for _, okBody := range []string{`{"request":"/collection/326","code":200}`, ``} {
		body = okBody
		if err := c.DeleteCollection(context.Background(), 326); err != nil {
			t.Fatalf("DeleteCollection success body %q: %v", okBody, err)
		}
	}
}
