package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// BenchmarkRestApi_GetFans measures GET /fan/, which REST clients (e.g. fan2go-tui) poll.
func BenchmarkRestApi_GetFans(b *testing.B) {
	rest := CreateRestService(createTestRegistry(b), nil)
	b.ReportAllocs()
	for b.Loop() {
		req := httptest.NewRequest(http.MethodGet, "/fan/", nil)
		rec := httptest.NewRecorder()
		rest.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d", rec.Code)
		}
	}
}
