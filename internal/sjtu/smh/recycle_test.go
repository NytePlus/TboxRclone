package smh

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRecycleDirectoryReceipt(t *testing.T) {
	const item = `{"type":"dir","remainingTime":10,"originalPath":["root","tree"],"recycledItemId":18446744073709551615,"spaceId":"space"}`
	for _, tc := range []struct {
		name, second string
		success      bool
	}{
		{"match", item, true},
		{"other ID", strings.Replace(item, "18446744073709551615", "9", 1), false},
		{"other space", strings.Replace(item, `"space"`, `"another"`, 1), false},
		{"other type", strings.Replace(item, `"dir"`, `"file"`, 1), false},
		{"expired", strings.Replace(item, "10", "0", 1), false},
		{"bad segments", strings.Replace(item, `"root","tree"`, `"root/tree"`, 1), false},
		{"case variant", strings.Replace(item, "tree", "Tree", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := clientAt(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/v1/recycled/lib/space" {
					t.Error("expected scoped read")
				}
				if calls.Add(1) == 1 {
					_, _ = io.WriteString(w, `{"contents":[{"recycledItemId":1}],"totalNum":2,"nextMarker":9007199254740993}`)
					return
				}
				if r.URL.Query().Get("marker") != "9007199254740993" {
					t.Error("incorrect cursor")
				}
				fmt.Fprintf(w, `{"totalNum":2,"contents":[%s]}`, tc.second)
			})
			err := c.VerifyRecycledDirectory(t.Context(), "root/tree", "18446744073709551615")
			if (err == nil) != tc.success || calls.Load() != 2 {
				t.Fatalf("err=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestRecycleRepeatedPage(t *testing.T) {
	var calls atomic.Int32
	c := clientAt(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"contents":[{"recycledItemId":1}],"totalNum":3,"nextMarker":"repeat"}`)
	})
	if err := c.VerifyRecycledDirectory(t.Context(), "root/tree", "9"); !errors.Is(err, ErrProtocol) || calls.Load() != 2 {
		t.Fatal(err, calls.Load())
	}
	if _, err := c.TrashDirectory(t.Context(), ""); !errors.Is(err, ErrProtocol) || calls.Load() != 2 {
		t.Fatal("empty root reached transport", err)
	}
}

func TestRecycledFileRequiresUniqueFixture(t *testing.T) {
	const item = `{"type":"file","remainingTime":10,"originalPath":["root","f"],"size":"42","recycledItemId":9007199254740993,"spaceId":"space"}`
	for _, tc := range []struct {
		name, first, last string
		ok                bool
	}{
		{"match", `{"recycledItemId":1}`, item, true},
		{"duplicate", item, item, false},
		{"other space", `{}`, strings.Replace(item, `"space"`, `"elsewhere"`, 1), false},
		{"other path", `{}`, strings.Replace(item, "root", "other", 1), false},
		{"expired", `{}`, strings.Replace(item, ":10,", ":0,", 1), false},
		{"unknown size", `{}`, strings.Replace(item, `"42"`, "null", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := clientAt(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/v1/recycled/lib/space" {
					t.Error("not a scoped read")
				}
				if r.URL.Query().Get("marker") == "" {
					fmt.Fprintf(w, `{"totalNum":2,"contents":[%s],"nextMarker":1}`, tc.first)
					return
				}
				fmt.Fprintf(w, `{"totalNum":2,"contents":[%s]}`, tc.last)
			})
			id, size, err := c.RecycledFile(t.Context(), "root/f")
			if (err == nil) != tc.ok || tc.ok && (id != "9007199254740993" || size != 42) {
				t.Fatal(id, size, err)
			}
		})
	}
}
