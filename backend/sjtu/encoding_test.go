package sjtu

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/lib/encoder"
)

func TestCloudNameEncoding(t *testing.T) {
	names := []string{"plain", "中文", `?"<>:*|\`, "invalid\xfe", "？", "＼", "‛", " leading", "trailing ", "' % + &", ".", ".."}
	seen := map[string]string{}
	f := &Fs{BackendRoot: "codex-api-lab/" + encoder.Standard.Encode("root?"), Opt: Options{Enc: DefaultEncoding}}
	for _, raw := range names {
		standard := encoder.Standard.Encode(raw)
		cloud, err := f.FullPath(standard)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		name := cloud[strings.LastIndex(cloud, "/")+1:]
		if !utf8.ValidString(cloud) || strings.ContainsAny(name, `?"<>:*|\`) {
			t.Fatalf("unsafe cloud name %q", name)
		}
		if old, ok := seen[name]; ok {
			t.Fatalf("collision: %q and %q", old, raw)
		}
		seen[name] = raw
		if got := f.Opt.Enc.ToStandardName(name); got != standard {
			t.Fatalf("roundtrip %q: %q != %q", raw, got, standard)
		}
		if !strings.Contains(cloud, "root？/") {
			t.Fatalf("root not encoded: %q", cloud)
		}
	}
	for _, invalid := range []string{"/x", "x/", "x//y", "../x", "x/../y", "./x"} {
		if _, err := f.FullPath(invalid); err == nil {
			t.Fatalf("accepted traversal/ambiguous path %q", invalid)
		}
	}
	if smh.ValidatePath("invalid\xfe") == nil {
		t.Fatal("raw SDK accepted invalid UTF-8")
	}
}

func TestPathsUseEachRemoteRootOnce(t *testing.T) {
	src := &Fs{BackendRoot: "lab/src?", Opt: Options{Enc: DefaultEncoding}}
	dst := &Fs{BackendRoot: "lab/dst?", Opt: Options{Enc: DefaultEncoding}}
	from, to, err := dst.paths(src, "a?/file", "b?/copy")
	if err != nil || from != "lab/src？/a？/file" || to != "lab/dst？/b？/copy" {
		t.Fatalf("source=%q target=%q err=%v", from, to, err)
	}
}
