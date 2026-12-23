package api

import "testing"

// SetUploadLimit lowers the limit of an uploaded file until the test ends.
func SetUploadLimit(t testing.TB, limit int64) {
	before := maxUploadBytes
	maxUploadBytes = limit
	t.Cleanup(func() { maxUploadBytes = before })
}
