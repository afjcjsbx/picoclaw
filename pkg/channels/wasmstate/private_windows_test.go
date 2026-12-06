package wasmstate

import (
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestDatabaseInheritsAnOwnerOnlyACL(t *testing.T) {
	home := t.TempDir()
	store := openFixture(t, home, fixtureAccount)
	path := filepath.Join(home, stateDirectory, store.accountKey+".sqlite3")
	security, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	require.NoError(t, err)
	acl, _, err := security.DACL()
	require.NoError(t, err)
	require.NotNil(t, acl)
	require.Equal(t, uint16(1), acl.AceCount)
	var access *windows.ACCESS_ALLOWED_ACE
	require.NoError(t, windows.GetAce(acl, 0, &access))
	require.Equal(t, uint8(windows.ACCESS_ALLOWED_ACE_TYPE), access.Header.AceType)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	require.NoError(t, err)
	require.True(t, (*windows.SID)(unsafe.Pointer(&access.SidStart)).Equals(user.User.Sid))
}
