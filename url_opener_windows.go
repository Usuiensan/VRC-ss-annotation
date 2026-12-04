//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	shell32DLL    = syscall.NewLazyDLL("shell32.dll")
	shellExecuteW = shell32DLL.NewProc("ShellExecuteW")
)

func openURLInSystemBrowser(rawURL string) error {
	validated, ok := isAllowedBrowserURL(rawURL)
	if !ok {
		return fmt.Errorf("許可されていないURLスキームまたは不正なURLです: %q", rawURL)
	}
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	urlPtr, err := syscall.UTF16PtrFromString(validated)
	if err != nil {
		return err
	}
	const swShowNormal = 1
	ret, _, callErr := shellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(urlPtr)),
		0,
		0,
		swShowNormal,
	)
	if ret <= 32 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return fmt.Errorf("ブラウザ起動に失敗しました (code=%d): %w", ret, callErr)
		}
		return fmt.Errorf("ブラウザ起動に失敗しました (code=%d)", ret)
	}
	return nil
}
