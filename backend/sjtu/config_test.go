package sjtu

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nyte/TboxRclone/internal/testkit/leasefixture"
	"github.com/rclone/rclone/fs/config/configmap"
)

func TestMain(m *testing.M) { os.Exit(leasefixture.Run(m)) }

func TestRuntimePolicyComesFromBackendConfig(t *testing.T) {
	dir := leasefixture.TempDir(t)
	fsys, err := NewFs(context.Background(), "configured", "", configmap.Simple{
		"library_id": "library", "space_id": "space", "token_file": filepath.Join(dir, "token"),
		"state_dir": filepath.Join(dir, "state"), "ownership_dir": filepath.Join(dir, "owners"),
		"request_timeout": "17s", "read_retries": "1", "read_retry_delay": "350ms",
		"read_chunk_size": "5M", "verify_concurrency": "3",
		"transfer_retries": "2", "transfer_retry_delay": "3s", "multipart_part_size": "8M",
		"multipart_concurrency": "7", "multipart_batch_size": "23", "max_active_mutations": "6",
	})
	if err != nil {
		t.Fatal(err)
	}
	f := fsys.(*Fs)
	if f.Opt.UploadMode != "durable" || f.Opt.LabPurge || f.Features().Purge != nil || f.Features().Copy != nil {
		t.Fatal("unexpected write or upload defaults")
	}
	if f.Opt.VerifyMode != "fast" {
		t.Fatal(f.Opt.VerifyMode)
	}
	if f.Client.HTTP.Timeout != 17*time.Second || f.Client.ReadRetries != 1 || f.Client.ReadRetryDelay != 350*time.Millisecond || f.Client.ReadChunkSize != 5<<20 || f.Client.VerifyWorkers != 3 {
		t.Fatalf("read policy not applied: %+v", f.Client)
	}
	if f.Client.TransferRetries != 2 || f.Client.TransferRetryDelay != 3*time.Second {
		t.Fatalf("transfer retry policy not applied: %+v", f.Client)
	}
	if f.Client.MultipartPartSize != 8<<20 || f.Client.MultipartWorkers != 7 || f.Client.MultipartBatchSize != 23 || f.Opt.MaxActiveMutations != 6 {
		t.Fatalf("multipart/mutation policy not applied: client=%+v options=%+v", f.Client, f.Opt)
	}
}

func TestRuntimePolicyRejectsUnsafeRanges(t *testing.T) {
	for key, value := range map[string]string{
		"verify_mode": "auto", "read_retries": "11", "transfer_retries": "11", "multipart_part_size": "512K",
		"read_chunk_size": "65M", "verify_concurrency": "9",
		"multipart_concurrency": "33", "multipart_batch_size": "51", "max_active_mutations": "65",
	} {
		t.Run(key, func(t *testing.T) {
			dir := leasefixture.TempDir(t)
			values := configmap.Simple{
				"library_id": "library", "space_id": "space", "token_file": filepath.Join(dir, "token"),
				"state_dir": filepath.Join(dir, "state"), "ownership_dir": filepath.Join(dir, "owners"), key: value,
			}
			if _, err := NewFs(context.Background(), "invalid", "", values); err == nil {
				t.Fatal("unsafe value accepted")
			}
		})
	}
}

func TestExplicitStrictMode(t *testing.T) {
	dir := leasefixture.TempDir(t)
	f, err := NewFs(t.Context(), "strict", "", configmap.Simple{"library_id": "library", "space_id": "space", "token_file": filepath.Join(dir, "token"), "state_dir": filepath.Join(dir, "state"), "ownership_dir": filepath.Join(dir, "owners"), "verify_mode": "strict"})
	if err != nil || f.(*Fs).Opt.VerifyMode != "strict" {
		t.Fatal(err)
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

func TestFeaturesDeclareCloudNameCaseInsensitivity(t *testing.T) {
	dir := leasefixture.TempDir(t)
	f, err := NewFs(t.Context(), "features", "", configmap.Simple{
		"library_id": "library", "space_id": "space", "token_file": filepath.Join(dir, "token"),
		"state_dir": filepath.Join(dir, "state"), "ownership_dir": filepath.Join(dir, "owners"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !f.Features().CaseInsensitive {
		t.Fatal("SMH name matching must be advertised as case-insensitive")
	}
}
