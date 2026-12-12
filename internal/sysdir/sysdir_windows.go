package sysdir

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// Directory: SYSTEM + Administrators full, users
	// read & execute; inherited by what's created inside; no inheritance
	// from ProgramData (which lets users add files).
	dirSDDL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"
	// Secret file: SYSTEM + Administrators only, plus its owner (OW, so its
	// creator can replace it; Check requires the owner to be SYSTEM or
	// Administrators anyway).
	privateSDDL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;OW)"
	// Public file: like the directory.
	publicSDDL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;OW)(A;;0x1200a9;;;BU)"

	// Rights that let a principal change an object or its children.
	writeish = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
		windows.FILE_WRITE_ATTRIBUTES | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
		windows.GENERIC_WRITE | windows.GENERIC_ALL | 0x40 /* FILE_DELETE_CHILD */
)

func attrs(sddl string) (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa, nil
}

func create(dir string) error {
	sa, err := attrs(dirSDDL)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	return windows.CreateDirectory(p, sa)
}

// trusted may own or write: SYSTEM, Administrators, TrustedInstaller, and
// any account in the local Administrators group. (An elevated admin's new
// folders are owned by their own account on modern Windows; an admin could
// do anything anyway. What we must refuse is an ordinary user.)
func trusted(sid *windows.SID) bool {
	switch {
	case sid.IsWellKnown(windows.WinLocalSystemSid), sid.IsWellKnown(windows.WinBuiltinAdministratorsSid),
		sid.String() == "S-1-3-4", // OWNER RIGHTS: the owner, checked separately
		sid.String() == "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464": // TrustedInstaller
		return true
	}
	return isLocalAdmin(sid)
}

var (
	netapi32               = windows.NewLazySystemDLL("netapi32.dll")
	pNetUserGetLocalGroups = netapi32.NewProc("NetUserGetLocalGroups")
)

// isLocalAdmin: is sid a user in the local Administrators group (directly
// or through a domain group)?
func isLocalAdmin(sid *windows.SID) bool {
	account, domain, use, err := sid.LookupAccount("")
	if err != nil || use != windows.SidTypeUser {
		return false
	}
	name, err := windows.UTF16PtrFromString(domain + `\` + account)
	if err != nil {
		return false
	}
	var buf *byte
	var read, total uint32
	const lgIncludeIndirect = 1
	r, _, _ := pNetUserGetLocalGroups.Call(0, uintptr(unsafe.Pointer(name)), 0, lgIncludeIndirect,
		uintptr(unsafe.Pointer(&buf)), 0xFFFFFFFF /* MAX_PREFERRED_LENGTH */, uintptr(unsafe.Pointer(&read)), uintptr(unsafe.Pointer(&total)))
	if r != 0 || buf == nil {
		return false
	}
	defer windows.NetApiBufferFree(buf)
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return false
	}
	adminName, _, _, err := admins.LookupAccount("")
	if err != nil {
		return false
	}
	for _, g := range unsafe.Slice((**uint16)(unsafe.Pointer(buf)), read) { // LOCALGROUP_USERS_INFO_0
		if windows.UTF16PtrToString(g) == adminName {
			return true
		}
	}
	return false
}

// checkOne: owner is trusted and no allow-ACE gives anyone else write rights.
func checkOne(path string, _ bool) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !trusted(owner) {
		return &Insecure{path, "not owned by SYSTEM or Administrators"}
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if dacl == nil {
		return &Insecure{path, "no access control list: everyone has full access"}
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) != nil {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Mask&writeish == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 && sid.IsWellKnown(windows.WinCreatorOwnerSid) {
			continue // applies to children, whose owners we check
		}
		if !trusted(sid) {
			return &Insecure{path, sid.String() + " may write to it"}
		}
	}
	return nil
}

// writeAtomic creates a new file with its final security descriptor, then
// moves it over path (a replaced file's old ACL doesn't survive).
func writeAtomic(path string, data []byte, private bool) error {
	sddl := publicSDDL
	if private {
		sddl = privateSDDL
	}
	sa, err := attrs(sddl)
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), ".tmp-"+rand.Text()[:12])
	p, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), tmp)
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp)
		if werr != nil {
			return werr
		}
		return cerr
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
