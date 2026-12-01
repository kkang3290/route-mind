package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestAdminRepliesPreserveResourceAndPageEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply func(http.ResponseWriter, any, error)
		value any
		want  string
	}{
		{"resource", adminReply, map[string]any{"id": "one"}, `{"data":{"id":"one"}}`},
		{"page", adminPageReply, map[string]any{"data": []string{"one"}, "next_cursor": "two"}, `{"data":["one"],"next_cursor":"two"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			tc.reply(w, tc.value, nil)
			var got, want any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if w.Code != 200 || !reflect.DeepEqual(got, want) {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			w = httptest.NewRecorder()
			tc.reply(w, tc.value, llm.Failure("not_found", "missing", 404))
			if w.Code != 404 {
				t.Fatalf("error status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}
