package daemon

import (
	"os"

	"golang.org/x/sys/windows"
)

// chmod changes who can access a file. Windows has no permission bits, so a
// mode with access for others becomes a list that lets everyone read.
func chmod(path string, mode os.FileMode) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	dacl := "D:P(A;;FA;;;" + user.User.Sid.String() + ")"
	if mode&0077 != 0 {
		dacl += "(A;;FR;;;WD)"
	}
	sd, err := windows.SecurityDescriptorFromString(dacl)
	if err != nil {
		return err
	}
	list, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, list, nil)
}
