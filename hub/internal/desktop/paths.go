package desktop

import (
	"os"
	"path/filepath"
)

func Home() string {
	if s := os.Getenv("LUMI_HOME"); s != "" {
		return s
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		panic(err)
	}
	return filepath.Join(dir, "lumi-dock")
}
