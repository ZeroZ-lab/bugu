package gui

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// loginAskedFile 存在于数据目录里,表示已经询问过是否开机自启(G12)。
const loginAskedFile = "asked-open-at-login"

// askLoginOnce 报告这次启动要不要询问是否开机自启(G12):没有问过、也还没开启时问,只问一次。
// 先记下问过再问,记不下就不问,免得每次启动都弹出来。
func askLoginOnce(home string, enabled bool) (bool, error) {
	f, err := os.OpenFile(filepath.Join(home, loginAskedFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !enabled, f.Close()
}
