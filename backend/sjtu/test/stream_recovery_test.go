package test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/nyte/TboxRclone/internal/sjtu/transfer"
	"github.com/rclone/rclone/fs/config/configmap"
)

func TestStreamInitLossRequiresExplicitResolution(t *testing.T) {
	for _, mode := range []string{"simple", "multipart"} {
		t.Run(mode, func(t *testing.T) {
			sim := newContractSMH(t)
			f := streamFS(t, sim, mode)
			var writes atomic.Int32
			observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
				if r.Method != "GET" {
					writes.Add(1)
					res, err := next.RoundTrip(r)
					if err != nil {
						return res, err
					}
					res.Body.Close()
					return nil, io.ErrUnexpectedEOF
				}
				return next.RoundTrip(r)
			})
			in := &countedInput{Reader: strings.NewReader("source")}
			err := putInput(t.Context(), f, in, 6)
			checkMutationError(t, err)
			rec := oneRemoteRecord(t, f)
			if rec.State != "InitSent" || in.n.Load() != 0 || !errors.Is(err, smh.ErrUnknown) {
				t.Fatal(rec.State, err)
			}
			if err = putInput(t.Context(), f, in, 6); !errors.Is(err, journal.ErrPending) {
				t.Fatal("automatic replay permitted", err)
			}
			s, err := journal.Open(f.Opt.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err = transfer.Abort(t.Context(), s, f.Client, &rec); err != nil || rec.State != "Aborted" || writes.Load() != 1 {
				t.Fatal("abort should only check path absence", rec.State, err, writes.Load())
			}
		})
	}
}

func TestStreamVerificationRejectsSameSizeCorruption(t *testing.T) {
	sim := newContractSMH(t)
	f := streamFS(t, sim, "multipart")
	var confirms, aborts atomic.Int32
	observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
		if r.Method == "DELETE" {
			aborts.Add(1)
		}
		res, err := next.RoundTrip(r)
		if r.URL.Query().Has("confirm") {
			confirms.Add(1)
			sim.seedFile("stream.bin", "xxxxxx", "")
		}
		return res, err
	})
	err := putInput(t.Context(), f, strings.NewReader("source"), 6)
	checkMutationError(t, err)
	rec := oneRemoteRecord(t, f)
	if rec.State != "CommitSent" || rec.SHA256 == "" {
		t.Fatal("mismatch incorrectly committed")
	}
	if err = recoverRecord(t, f, &rec); err == nil || confirms.Load() != 1 || aborts.Load() != 0 {
		t.Fatal("unsafe reconciliation", err)
	}
	sim.seedFile("stream.bin", "source", "")
	if err = recoverRecord(t, f, &rec); err != nil || rec.State != "Committed" {
		t.Fatal(rec.State, err)
	}
}

func TestStreamingRespectsDeclaredUploadLimit(t *testing.T) {
	sim := newContractSMH(t)
	for _, mode := range []string{"simple", "multipart"} {
		f := capabilityFS(t, sim, configmap.Simple{"upload_mode": mode, "max_upload": "2B"})
		var calls atomic.Int32
		observeRequests(f, func(r *http.Request, next http.RoundTripper) (*http.Response, error) {
			calls.Add(1)
			return next.RoundTrip(r)
		})
		in := &countedInput{Reader: strings.NewReader("source")}
		if err := putInput(t.Context(), f, in, 6); !errors.Is(err, journal.ErrUploadTooLarge) || calls.Load() != 0 || in.n.Load() != 0 {
			t.Fatalf("mode %s reached reader or cloud for known excess: %v", mode, err)
		}
	}
}

func TestUnsafeCapabilitySettingsRejected(t *testing.T) {
	for _, settings := range []configmap.Simple{
		{"lab_purge": "true", "lab_writes": "true", "lab_delete": "false"},
		{"lab_purge": "true", "lab_writes": "false", "lab_delete": "true"},
		{"upload_mode": "automatic"},
	} {
		_, err := NewFs(t.Context(), "invalid", "", settings)
		if err == nil || !strings.Contains(err.Error(), "lab_purge") && !strings.Contains(err.Error(), "upload_mode") {
			t.Fatal("invalid options were not rejected early", err)
		}
	}
}
