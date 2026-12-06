package wasmstate

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func makePrivateDirectory(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sid := user.User.Sid
	owner := sid.String()
	// Only this user may access the directory. The SQLite database and its
	// recovery journal inherit the same permissions when they are created.
	descriptor, err := windows.SecurityDescriptorFromString("O:" + owner + "D:P(A;OICI;GA;;;" + owner + ")")
	if err != nil {
		return err
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: descriptor}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(name, &attributes); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("delivery state directory must be a directory")
	}
	actual, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	actualOwner, _, err := actual.Owner()
	if err != nil {
		return err
	}
	acl, _, err := actual.DACL()
	if err != nil {
		return err
	}
	control, _, err := actual.Control()
	if err != nil {
		return err
	}
	if actualOwner == nil || !actualOwner.Equals(sid) || acl == nil || acl.AceCount != 1 ||
		control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("delivery state directory requires a protected owner-only ACL")
	}
	var access *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &access); err != nil {
		return err
	}
	const inheritance = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	if access.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || access.Header.AceFlags != inheritance ||
		!(*windows.SID)(unsafe.Pointer(&access.SidStart)).Equals(sid) {
		return errors.New("delivery state directory requires owner-only inheritance")
	}
	return nil
}

// Database files are created inside the directory protected above.
func checkPrivateFile(os.FileInfo) error { return nil }
