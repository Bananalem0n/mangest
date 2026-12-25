package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mangest/internal/sandbox"
)

func TestReadIsolationResponse(t *testing.T) {
	s := New(Config{})
	refusal := fmt.Errorf("private detail: %w", sandbox.ErrReadIsolation)
	for name, err := range map[string]error{"inventory": inventoryError(refusal), "connection": serverError(refusal, ""), "facts": factsError(refusal)} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.writeError(w, httptest.NewRequest("POST", "/", nil), err)
			var body errorBody
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusInternalServerError || body.Error.Code != "internal_error" || !strings.Contains(body.Error.Message, "sandbox") || strings.Contains(w.Body.String(), "private detail") {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
}
