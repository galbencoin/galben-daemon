package logging

import (
	"os"

	api "galben.org/node/walletapi"
	"golang.org/x/sys/windows"
)

// privateFile requires a regular file with a single link that only its owner
// can use.
func privateFile(path string, info os.FileInfo) bool {
	current, err := api.StatPrivateFile(path)
	if err != nil || !os.SameFile(info, current) {
		return false
	}
	// The number of links is only available through an open handle.
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var data windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(h, &data) == nil && data.NumberOfLinks == 1
}
