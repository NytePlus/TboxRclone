// Package sjtu registers the experimental SJTU cloud drive backend.
package sjtu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	drive "github.com/nyte/TboxRclone/internal/sjtu"
	"github.com/nyte/TboxRclone/internal/sjtu/cloudpath"
	"github.com/nyte/TboxRclone/internal/sjtu/defaults"
	"github.com/nyte/TboxRclone/internal/sjtu/smh"
	"github.com/rclone/rclone/backend/overview"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/lib/encoder"
)

const DefaultEncoding = encoder.Display | encoder.EncodeWin | encoder.EncodeBackSlash | encoder.EncodeInvalidUtf8

func init() {
	fs.Register(&fs.RegInfo{Name: "sjtu", Description: "SJTU cloud drive (experimental)", NewFs: NewFs, Config: configure,
		Overview: &overview.BackendConfig{
			Backend: "sjtu", Name: "SJTU cloud drive (experimental)",
			IntegrationTests: "Incomplete; destructive operations disabled",
			DataIntegrity:    "Experimental; conditional overwrite not established",
		}, Options: []fs.Option{
			{Name: "encoding", Default: DefaultEncoding, Advanced: true, Help: "Reversible cloud filename encoding. Keep fixed for an existing managed root."},
			{Name: "endpoint", Advanced: true, Default: defaults.Endpoint, Help: "SMH HTTPS origin."},
			{Name: "library_id", Advanced: true, Help: "Library ID from personal space credentials."},
			{Name: "space_id", Advanced: true, Help: "Space ID from personal space credentials."},
			{Name: "token_file", Advanced: true, Help: "Absolute path to a private access token file; reread on each request."},
			{Name: "user_token_file", Help: "Absolute path only (never paste a token). Private UserToken file for automatic personal-space token refresh; takes precedence over token_file."},
			{Name: "organization_id", Advanced: true, Default: defaults.OrganizationID, Help: "Organization ID for personal-space token refresh."},
			{Name: "state_dir", Help: "Absolute path to a private durable upload journal directory. Leave blank for per-space storage under the user configuration directory."},
			{Name: "ownership_dir", Advanced: true, Help: "Shared private cloud-space ownership registry; defaults to the user configuration directory. All service and recovery processes must share it."},
			{Name: "lab_writes", Advanced: true, Default: false, Help: "Enable experimental create-only writes below the explicitly configured remote root; not a release safety guarantee."},
			{Name: "lab_overwrite", Advanced: true, Default: false, Help: "Allow direct sequential overwrite. WebDAV COPY and MOVE may delete the destination first even when disabled."},
			{Name: "lab_move", Advanced: true, Default: false, Help: "Experimental native file and directory moves under the single-controlled-client contract; requires lab_writes."},
			{Name: "lab_delete", Advanced: true, Default: false, Help: "Enable trash deletion including per-item recursive WebDAV DELETE. Requires lab_writes."},
			{Name: "lab_purge", Advanced: true, Default: false, Help: "Allow native purge with verified recycle retention. Requires lab_writes and lab_delete. Does not control WebDAV recursive deletion."},
			{Name: "max_spool", Advanced: true, Default: fs.SizeSuffix(defaults.MaxSpoolBytes), Help: "Aggregate logical spool budget including completed, pending and orphan data. Unknown-length inputs reserve max_upload. Does not reserve physical disk blocks."},
			{Name: "max_upload", Advanced: true, Default: fs.SizeSuffix(defaults.MaxUploadBytes), Help: "Maximum size of a single upload."},
			{Name: "upload_mode", Default: defaults.UploadMode, Advanced: true, Help: "durable keeps a recoverable spool. For new files of known positive size, multipart streams bounded chunks and simple streams up to 1 MiB. Other inputs keep the durable path. Streaming may require the caller to resend the whole file."},
			{Name: "request_timeout", Default: fs.Duration(defaults.RequestTimeout), Advanced: true, Help: "Timeout for one SMH HTTP request."},
			{Name: "read_chunk_size", Default: fs.SizeSuffix(defaults.ReadChunkSize), Advanced: true, Help: "Maximum bytes per cloud content request, including verification (1-64 MiB)."},
			{Name: "verify_mode", Default: defaults.VerifyMode, Advanced: true, Help: "Durable upload verification: fast (native CRC64) or strict (full SHA-256 readback). Streaming always uses SHA-256 readback."},
			{Name: "verify_concurrency", Default: defaults.VerifyWorkers, Advanced: true, Help: "Parallel ranges per full-file verification (1-8), limited to 128 MiB of buffered payload per file."},
			{Name: "read_retries", Default: defaults.ReadRetries, Advanced: true, Help: "Retries for transport failures on read-only SMH requests."},
			{Name: "read_retry_delay", Default: fs.Duration(defaults.ReadRetryDelay), Advanced: true, Help: "Base linear delay between read-only transport retries."},
			{Name: "transfer_retries", Default: defaults.TransferRetries, Advanced: true, Help: "Recovery attempts after transient multipart failures; confirmations are never replayed."},
			{Name: "transfer_retry_delay", Default: fs.Duration(defaults.TransferRetryDelay), Advanced: true, Help: "Base exponential delay between multipart recovery attempts."},
			{Name: "multipart_part_size", Default: fs.SizeSuffix(defaults.MultipartPartSize), Advanced: true, Help: "Part size for newly prepared multipart uploads; existing journals retain their recorded size."},
			{Name: "multipart_concurrency", Default: defaults.MultipartWorkers, Advanced: true, Help: "Concurrent part uploads within one file."},
			{Name: "multipart_batch_size", Default: defaults.MultipartBatchSize, Advanced: true, Help: "Signed parts requested per SMH batch (maximum 50)."},
			{Name: "max_active_mutations", Default: defaults.MaxActiveMutations, Advanced: true, Help: "Concurrent file mutations for one cloud space in this process."},
		}})
}

// Options configures one account and the persistent journal.
type Options struct {
	Enc                  encoder.MultiEncoder `config:"encoding"`
	Endpoint             string               `config:"endpoint"`
	Library              string               `config:"library_id"`
	Space                string               `config:"space_id"`
	TokenFile            string               `config:"token_file"`
	UserTokenFile        string               `config:"user_token_file"`
	Organization         string               `config:"organization_id"`
	StateDir             string               `config:"state_dir"`
	OwnershipDir         string               `config:"ownership_dir"`
	LabWrites            bool                 `config:"lab_writes"`
	LabOverwrite         bool                 `config:"lab_overwrite"`
	LabDelete            bool                 `config:"lab_delete"`
	LabPurge             bool                 `config:"lab_purge"`
	LabMove              bool                 `config:"lab_move"`
	MaxSpool             fs.SizeSuffix        `config:"max_spool"`
	MaxUpload            fs.SizeSuffix        `config:"max_upload"`
	UploadMode           string               `config:"upload_mode"`
	RequestTimeout       fs.Duration          `config:"request_timeout"`
	ReadChunkSize        fs.SizeSuffix        `config:"read_chunk_size"`
	VerifyMode           string               `config:"verify_mode"`
	VerifyConcurrency    int                  `config:"verify_concurrency"`
	ReadRetries          int                  `config:"read_retries"`
	ReadRetryDelay       fs.Duration          `config:"read_retry_delay"`
	TransferRetries      int                  `config:"transfer_retries"`
	TransferRetryDelay   fs.Duration          `config:"transfer_retry_delay"`
	MultipartPartSize    fs.SizeSuffix        `config:"multipart_part_size"`
	MultipartConcurrency int                  `config:"multipart_concurrency"`
	MultipartBatchSize   int                  `config:"multipart_batch_size"`
	MaxActiveMutations   int                  `config:"max_active_mutations"`
}

// Fs represents one SJTU directory.
type Fs struct {
	BackendName, BackendRoot string
	WriteBoundary            string
	Opt                      Options
	Client                   *smh.Client
	FeatureSet               *fs.Features
}

// Object captures metadata for a specific remote content version.
type Object struct {
	Backend    *Fs
	RemotePath string
	Item       smh.Item
}

// NewFs creates a backend. Destructive capabilities remain disabled until validated.
func NewFs(ctx context.Context, name, root string, m configmap.Mapper) (fs.Fs, error) {
	opt := Options{VerifyMode: defaults.VerifyMode, Enc: DefaultEncoding, Endpoint: defaults.Endpoint, MaxUpload: fs.SizeSuffix(defaults.MaxUploadBytes), MaxSpool: fs.SizeSuffix(defaults.MaxSpoolBytes), Organization: defaults.OrganizationID, UploadMode: defaults.UploadMode,
		RequestTimeout: fs.Duration(defaults.RequestTimeout), ReadRetries: defaults.ReadRetries, ReadRetryDelay: fs.Duration(defaults.ReadRetryDelay),
		ReadChunkSize: fs.SizeSuffix(defaults.ReadChunkSize), VerifyConcurrency: defaults.VerifyWorkers,
		TransferRetries: defaults.TransferRetries, TransferRetryDelay: fs.Duration(defaults.TransferRetryDelay), MultipartPartSize: fs.SizeSuffix(defaults.MultipartPartSize),
		MultipartConcurrency: defaults.MultipartWorkers, MultipartBatchSize: defaults.MultipartBatchSize, MaxActiveMutations: defaults.MaxActiveMutations}
	if err := configstruct.Set(m, &opt); err != nil {
		return nil, err
	}
	if err := opt.policy().Validate(); err != nil {
		return nil, err
	}
	root = strings.Trim(root, "/")
	if err := validateStandardPath(root, opt.Enc); err != nil {
		return nil, err
	}
	c, err := opt.connection().Connect()
	if err != nil {
		return nil, err
	}
	if opt.StateDir, err = drive.StatePath(opt.StateDir, c.Scope()); err != nil {
		return nil, err
	}
	f := &Fs{BackendName: name, BackendRoot: root, Opt: opt, Client: c}
	d := f.drive()
	if err = d.Bind(opt.OwnershipDir); err != nil {
		return nil, err
	}
	f.WriteBoundary = d.WriteBoundary
	// SMH resolves names case-insensitively. Advertising the opposite lets the
	// VFS cache hold both Case.bin and case.bin even though the second upload
	// replaces the first cloud object. That hides the collision from clients
	// such as Finder and leaves a stale entry in the mounted directory.
	f.FeatureSet = (&fs.Features{CaseInsensitive: true, CanHaveEmptyDirectories: true, ReadMimeType: true}).Fill(ctx, f)
	if !opt.LabMove {
		f.FeatureSet.Move = nil
	}
	if !opt.LabWrites {
		f.FeatureSet.Copy = nil
	}
	// With ordinary deletion enabled the handler must remain installed
	// even when lab_purge is off. A nil Purge would make operations.Purge
	// silently recurse through Remove and Rmdir instead.
	if !opt.LabWrites || !opt.LabDelete {
		f.FeatureSet.Purge = nil
	}
	isFile, err := d.RootIsFile(ctx)
	if err != nil {
		return nil, err
	}
	if isFile {
		f.BackendRoot = path.Dir(root)
		if f.BackendRoot == "." {
			f.BackendRoot = ""
		}
		return f, fs.ErrorIsFile
	}
	return f, nil
}

func (f *Fs) Name() string             { return f.BackendName }
func (f *Fs) Root() string             { return f.BackendRoot }
func (f *Fs) String() string           { return "SJTU cloud drive " + f.BackendRoot }
func (f *Fs) Precision() time.Duration { return fs.ModTimeNotSupported }
func (f *Fs) Hashes() hash.Set         { return hash.NewHashSet() }
func (f *Fs) Features() *fs.Features   { return f.FeatureSet }

// Validate before joining: path.Join would silently erase traversal and empty segments.
func validateStandardPath(p string, enc encoder.MultiEncoder) error {
	if p != "" {
		for _, part := range strings.Split(p, "/") {
			if part == "" || part == "." || part == ".." {
				return errors.New("invalid path segment")
			}
		}
	}
	return cloudpath.ValidatePath(enc.FromStandardPath(p))
}

func (f *Fs) FullPath(p string) (string, error) {
	if err := validateStandardPath(p, f.Opt.Enc); err != nil {
		return "", err
	}
	if err := validateStandardPath(f.BackendRoot, f.Opt.Enc); err != nil {
		return "", err
	}
	joined := f.BackendRoot
	if p != "" {
		if joined != "" {
			joined += "/"
		}
		joined += p
	}
	return f.Opt.Enc.FromStandardPath(joined), nil
}

// List returns all immediate children or an explicit pagination error.
func (f *Fs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	p, e := f.FullPath(dir)
	if e != nil {
		return nil, e
	}
	items, e := f.drive().List(ctx, p)
	if e != nil {
		return nil, backendError(e)
	}
	out := make(fs.DirEntries, 0, len(items))
	for _, i := range items {
		remote := path.Join(dir, f.Opt.Enc.ToStandardName(i.Name))
		if i.Type == "dir" {
			out = append(out, fs.NewDir(remote, i.Modified).SetID(i.Inode))
		} else if i.IsFile() {
			out = append(out, &Object{f, remote, i})
		} else {
			return nil, fmt.Errorf("unsupported entry type %q", i.Type)
		}
	}
	return out, nil
}

// NewObject captures the current content validator.
func (f *Fs) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	p, e := f.FullPath(remote)
	if e != nil {
		return nil, e
	}
	i, e := f.drive().File(ctx, p)
	if e != nil {
		return nil, backendError(e)
	}
	return &Object{f, remote, i}, nil
}

// Put creates an object or updates an existing one using the configured policy.
func (f *Fs) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	o := &Object{Backend: f, RemotePath: src.Remote()}
	if e := o.Update(ctx, in, src, options...); e != nil {
		return nil, e
	}
	return o, nil
}

// PutStream also accepts unknown lengths and WebDAV size hints.
func (f *Fs) PutStream(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	return f.Put(ctx, in, src, options...)
}
