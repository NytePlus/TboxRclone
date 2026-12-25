package localfile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Inspect the opened object, including reparse points that Go does not
// classify as symlinks. Lock handles deny delete sharing for their lifetime.
func open(path string, access, share, creation uint32, dir bool) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if dir {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	h, err := windows.CreateFile(p, access, share, nil, creation, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(h, &info)
	if err == nil && (info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != dir) {
		err = errors.New("unexpected file type or reparse point")
	}
	if err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

const shareRW = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE

func OpenRead(path string) (*os.File, error) {
	return open(path, windows.GENERIC_READ, shareRW|windows.FILE_SHARE_DELETE, windows.OPEN_EXISTING, false)
}
func openLock(path string) (*os.File, error) {
	return open(path, windows.GENERIC_READ|windows.GENERIC_WRITE, shareRW, windows.OPEN_ALWAYS, false)
}
func TryLock(f *os.File, mode int) error {
	defer runtime.KeepAlive(f)
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if mode == Exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrBusy
	}
	return err
}
func Identity(f *os.File, _ os.FileInfo) (uint64, uint64, error) {
	defer runtime.KeepAlive(f)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return 0, 0, err
	}
	index := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	if index == 0 {
		return 0, 0, errors.New("missing file index")
	}
	return uint64(info.VolumeSerialNumber), index, nil
}

func privateDir(path string, _ os.FileInfo) bool {
	f, err := open(path, windows.GENERIC_READ, shareRW|windows.FILE_SHARE_DELETE, windows.OPEN_EXISTING, true)
	if err != nil {
		return false
	}
	defer f.Close()
	return Private(f, nil)
}

// Check the owner as well as grants, since an owner can rewrite the DACL.
// Reject unrecognized ACE forms and null DACLs. Inheritable grants matter
// for directories because new records and credentials inherit their ACL.
func Private(f *os.File, _ os.FileInfo) bool {
	defer runtime.KeepAlive(f)
	sd, err := windows.GetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	trusted := func(s *windows.SID) bool {
		return s != nil && (s.Equals(user.User.Sid) || s.IsWellKnown(windows.WinLocalSystemSid) || s.IsWellKnown(windows.WinBuiltinAdministratorsSid))
	}
	owner, _, err := sd.Owner()
	if err != nil || !trusted(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil {
			return false
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 && sid.IsWellKnown(windows.WinCreatorOwnerSid) {
			continue
		}
		if !trusted(sid) {
			return false
		}
	}
	return true
}

// Directory enumeration may report stale sizes for still-open reservations.
func SpoolInfo(dir string, e os.DirEntry) (os.FileInfo, error) {
	return PathInfo(filepath.Join(dir, e.Name()))
}

// Stat the open handle so os.SameFile uses the same file index we checked.
func PathInfo(path string) (os.FileInfo, error) {
	f, err := OpenRead(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}
