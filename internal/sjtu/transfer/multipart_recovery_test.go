package transfer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/nyte/TboxRclone/internal/sjtu/journal"
)

func TestMultipartLostPartAckSurvivesRestart(t *testing.T) {
	for _, source := range []bool{false, true} {
		t.Run(fmt.Sprintf("source=%t", source), func(t *testing.T) {
			m, c, s, r, payload := spoolFixture(t, source)
			m.dropPart = true
			if e := Start(context.Background(), s, c, r); e == nil {
				t.Fatal("lost acknowledgement accepted")
			}
			if r.State != "Uploading" || m.confirm != 0 {
				t.Fatal("premature confirmation")
			}
			dir := s.Dir
			s.Close()
			s, e := journal.Open(dir)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			records, e := s.Records()
			if e != nil || len(records) != 1 {
				t.Fatal(e)
			}
			r = &records[0]
			m.mu.Lock()
			putsBefore := map[int]int{}
			for number, puts := range m.puts {
				putsBefore[number] = puts
			}
			m.mu.Unlock()
			if e = Resume(context.Background(), s, c, r); e != nil {
				t.Fatal(e)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			for n, before := range putsBefore {
				if m.puts[n] != before {
					t.Errorf("server-listed part %d was retransmitted", n)
				}
			}
			if r.State != "Committed" || m.init != 1 || m.confirm != 1 || m.puts[2] != 1 {
				t.Fatal("incorrect session replay", m.init, m.confirm, m.puts)
			}
			data, e := s.Data(r)
			if e != nil {
				t.Fatal(e)
			}
			defer data.Close()
			b, _ := io.ReadAll(data)
			if !bytes.Equal(b, payload) {
				t.Fatal("spool changed")
			}

		})
	}
}

func TestMultipartLostConfirmReconcilesWithoutReplay(t *testing.T) {
	for _, source := range []bool{false, true} {
		t.Run(fmt.Sprintf("source=%t", source), func(t *testing.T) {
			m, c, s, r, _ := spoolFixture(t, source)
			defer func() { s.Close() }()
			m.dropConfirm = true
			if e := Start(context.Background(), s, c, r); e == nil || r.State != "Unknown" {
				t.Fatal("lost confirm accepted", e, r.State)
			}
			dir := s.Dir
			s.Close()
			var err error
			s, err = journal.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			records, err := s.Records()
			if err != nil || len(records) != 1 {
				t.Fatal(records, err)
			}
			r = &records[0]
			if e := Resume(context.Background(), s, c, r); e != nil {
				t.Fatal(e)
			}
			if r.State != "Committed" || m.init != 1 || m.confirm != 1 {
				t.Fatal("replayed confirmation")
			}

		})
	}
}

func TestMultipartRejectsChangedRenewal(t *testing.T) {
	m, c, s, r, _ := fixture(t)
	defer s.Close()
	m.dropPart = true
	if e := Start(context.Background(), s, c, r); e == nil {
		t.Fatal("expected interrupted upload")
	}
	m.mu.Lock()
	delete(m.parts, 2) // Force a real missing part so Resume must request renewal.
	m.badRenew = true
	before := 0
	for _, n := range m.puts {
		before += n
	}
	m.mu.Unlock()
	if e := Resume(context.Background(), s, c, r); e == nil {
		t.Fatal("changed session accepted")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	after := 0
	for _, n := range m.puts {
		after += n
	}
	if after != before || m.confirm != 0 {
		t.Fatal("mutated changed session")
	}
}

func TestMultipartRecoveryFailsClosed(t *testing.T) {
	for _, mode := range []string{"scope", "spool", "part hash", "remote part", "missing session"} {
		t.Run(mode, func(t *testing.T) {
			m, c, s, r, _ := fixture(t)
			defer s.Close()
			m.dropPart = true
			if e := Start(context.Background(), s, c, r); e == nil {
				t.Fatal("expected interruption")
			}
			switch mode {
			case "scope":
				r.Scope = "other"
			case "spool":
				if e := os.WriteFile(filepath.Join(s.Dir, r.ID+".data"), []byte("corrupt"), 0600); e != nil {
					t.Fatal(e)
				}
			case "part hash":
				r.Parts[0].SHA256 = "wrong"
			case "remote part":
				m.mu.Lock()
				m.badPart = true
				for n := range m.parts {
					r.Parts[n-1].ETag = fmt.Sprintf(`"part%d"`, n)
				}
				m.mu.Unlock()
			case "missing session":
				r.UploadID = ""
			}
			if e := Resume(context.Background(), s, c, r); e == nil {
				t.Fatal("unsafe recovery accepted")
			}
			if m.confirm != 0 || m.init != 1 {
				t.Fatal("reinitialized or confirmed unsafe upload")
			}
		})
	}
}
