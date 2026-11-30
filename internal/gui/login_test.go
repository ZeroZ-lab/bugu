package gui

import (
	"path/filepath"
	"testing"
)

// G12: 首次启动时询问一次是否开机自启;问过之后,无论回答什么都不再问。已经开启的不问,也算问过。
func TestG12AskOpenAtLoginOnce(t *testing.T) {
	home := t.TempDir()
	if ask, err := askLoginOnce(home, false); err != nil || !ask {
		t.Fatalf("第一次启动应询问: %v, %v", ask, err)
	}
	if ask, err := askLoginOnce(home, false); err != nil || ask {
		t.Fatalf("问过之后不再问: %v, %v", ask, err)
	}

	enabled := t.TempDir()
	if ask, err := askLoginOnce(enabled, true); err != nil || ask {
		t.Fatalf("已经开启的不问: %v, %v", ask, err)
	}
	if ask, _ := askLoginOnce(enabled, false); ask {
		t.Fatal("开启过、后来在菜单里关掉的,也不再问")
	}

	if _, err := askLoginOnce(filepath.Join(home, "missing", "dir"), false); err == nil {
		t.Fatal("记不下问过时应报错,免得每次启动都问")
	}
}
