//go:build !windows

package main

import (
	"fmt"
	"os/exec"
	"runtime"
)

func openURLInSystemBrowser(rawURL string) error {
	validated, ok := isAllowedBrowserURL(rawURL)
	if !ok {
		return fmt.Errorf("許可されていないURLスキームまたは不正なURLです: %q", rawURL)
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", validated)
	} else {
		cmd = exec.Command("xdg-open", validated)
	}
	return cmd.Start()
}
