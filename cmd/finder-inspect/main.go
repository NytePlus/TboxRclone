// finder-inspect independently inventories a test directory through the cloud API.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
)

func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run() error {
	spaceFile := flag.String("space-file", "/secrets/space.json", "SMH library and space JSON")
	tokenFile := flag.String("token-file", "/secrets/user-token", "SMH user token file")
	maxDepth := flag.Int("max-depth", -1, "maximum directory recursion depth; -1 is unlimited")
	recycled := flag.String("recycled-file", "", "check a single isolated file in the recycle bin without restoring it")
	file := flag.String("file", "", "read only this relative file in full; not a directory inventory")
	timeout := flag.Duration("timeout", 2*time.Minute, "deadline for the entire inspection, including all ranges")
	flag.Parse()
	if *timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}
	if *file != "" && (path.IsAbs(*file) || path.Clean(*file) != *file || *file == "." || *file == ".." || strings.HasPrefix(*file, "../") || strings.Contains(*file, "\\")) {
		return fmt.Errorf("file must be a clean relative path inside root")
	}
	if *maxDepth < -1 {
		return fmt.Errorf("max-depth must be -1 or nonnegative")
	}
	if flag.NArg() != 1 || !strings.HasPrefix(flag.Arg(0), "codex-api-lab/") {
		return fmt.Errorf("isolated cloud directory required")
	}
	root := flag.Arg(0)
	if *recycled != "" && (*file != "" || !strings.HasPrefix(root, "codex-api-lab/ops-") ||
		smh.ValidatePath(root) != nil || smh.ValidatePath(*recycled) != nil) {
		return fmt.Errorf("recycle check requires an isolated ops root and a relative path")
	}
	var ids struct {
		Library string `json:"libraryId"`
		Space   string `json:"spaceId"`
	}
	b, e := os.ReadFile(*spaceFile)
	if e != nil {
		return e
	}
	if e = json.Unmarshal(b, &ids); e != nil {
		return e
	}
	c, e := smh.New(defaults.Endpoint, ids.Library, ids.Space, "")
	if e != nil {
		return e
	}
	if e = c.UseUserToken(*tokenFile, "1"); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	if *recycled != "" {
		p := root + "/" + *recycled
		id, size, err := c.RecycledFile(ctx, p)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"path": p, "recycled_item_id": id, "size": size})
	}
	files := map[string]any{}
	dirs := []string{}
	readFile := func(n string) error {
		info, e := c.Info(ctx, root+"/"+n)
		if e != nil {
			return e
		}
		r, e := c.Open(ctx, root+"/"+n, info, 0, -1)
		if e != nil {
			return e
		}
		h := sha256.New()
		size, e := io.Copy(h, r)
		ce := r.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
		files[n] = map[string]any{"size": size, "sha256": hex.EncodeToString(h.Sum(nil))}
		return nil
	}
	var walk func(string, int) error
	walk = func(rel string, depth int) error {
		p := root
		if rel != "" {
			p += "/" + rel
		}
		items, e := c.List(ctx, p)
		if e != nil {
			return e
		}
		for _, item := range items {
			n := item.Name
			if rel != "" {
				n = rel + "/" + n
			}
			if item.Type == "dir" {
				dirs = append(dirs, n)
				if *maxDepth >= 0 && depth >= *maxDepth {
					continue
				}
				if e = walk(n, depth+1); e != nil {
					return e
				}
				continue
			}
			if e := readFile(n); e != nil {
				return e
			}
		}
		return nil
	}
	method := "direct cloud list and full file reads, bypass WebDAV"
	if *file != "" {
		method = "targeted direct cloud full file read, bypass WebDAV; not a directory inventory"
		e = readFile(*file)
	} else {
		e = walk("", 0)
	}
	if e != nil {
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"root": root, "directories": dirs, "files": files, "method": method, "selected_file": *file, "max_depth": *maxDepth})
}
