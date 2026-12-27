package main

import (
	"golang.org/x/sys/windows/registry"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const extension = ".exe"

func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
func autostart(enable bool) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Run`, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if !enable {
		return key.DeleteValue("LumiDock")
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	return key.SetStringValue("LumiDock", `"`+path+`" --background`)
}

// The per-user installer can run before a desktop instance exists. Preserve
// the registry type, unexpanded variables and other entries in the user's Path.
func init() {
	if len(os.Args) != 2 || (os.Args[1] != "--register-cli" && os.Args[1] != "--unregister-cli") {
		return
	}
	if err := cliPath(os.Args[1] == "--register-cli"); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
func cliPath(add bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(exe)
	key, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	value, kind, err := key.GetStringValue("Path")
	if err != nil && err != registry.ErrNotExist {
		return err
	}
	parts := []string{}
	for _, s := range strings.Split(value, ";") {
		if value == "" {
			break
		}
		if strings.EqualFold(filepath.Clean(strings.Trim(s, `"`)), dir) {
			if add {
				return nil
			}
			continue
		}
		parts = append(parts, s)
	}
	if add {
		parts = append(parts, dir)
	}
	updated := strings.Join(parts, ";")
	if updated == value {
		return nil
	}
	if kind == registry.EXPAND_SZ {
		return key.SetExpandStringValue("Path", updated)
	}
	return key.SetStringValue("Path", updated)
}
