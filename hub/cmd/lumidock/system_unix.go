//go:build !windows

package main

import (
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
)

const extension = ""

func hideConsole(cmd *exec.Cmd) {}
func autostart(enable bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "autostart", "lumi-dock.desktop")
	data := "[Desktop Entry]\nType=Application\nName=lumi-dock\nExec=" + strconv.Quote(exe) + " --background\n"
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		file = filepath.Join(home, "Library", "LaunchAgents", "app.lumidock.plist")
		data = `<plist version="1.0"><dict><key>Label</key><string>app.lumidock</string><key>ProgramArguments</key><array><string>` + html.EscapeString(exe) + `</string><string>--background</string></array><key>RunAtLoad</key><true/></dict></plist>`
	}
	if !enable {
		err := os.Remove(file)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(data), 0600)
}
