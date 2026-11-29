//go:build darwin || linux

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bugu/internal/clock"
	"bugu/internal/task"
)

// watcher 建一个只监视 paths 的任务,步骤把 {payload} 原样输出。
func watcher(t *testing.T, d *Daemon, name string, paths ...string) {
	t.Helper()
	tk := command(name, "", "printf %s {payload}")
	tk.Trigger = task.Trigger{Watch: paths}
	create(t, d, tk)
}

// quiet 启动一个不自己评估的后台:评估只由测试里的 poll 推动,
// 免得后台循环的评估晚于测试写文件,把两次变化算到一起。
func quiet(t *testing.T, f *clock.Fake) *Daemon {
	t.Helper()
	d, err := Start(Options{Home: t.TempDir(), Listen: "127.0.0.1:0", Clock: f, Tick: 1 << 62})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// poll 让时钟走一个评估间隔,评估一次并等运行结束。
func poll(d *Daemon, f *clock.Fake) { advance(d, f, f.Now().Add(15*time.Second)) }

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stdout(t *testing.T, d *Daemon, r task.Run) string {
	t.Helper()
	logs, err := d.engine.Logs(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return logs.Stdout
}

// S10: 监视的目录里有文件新增,等它安静一个评估间隔之后运行一次,来源是 watch,
// 变化的文件路径作为 {payload};没有新变化就不再运行。目录按子目录递归,不看以 . 开头的文件。
func TestS10WatchRunsOnceAfterChangesSettle(t *testing.T) {
	f := clock.NewFake(epoch)
	d := quiet(t, f)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "old.txt"), "已经在了")
	watcher(t, d, "watch", dir)

	poll(d, f)
	if n := len(runs(t, d, "watch")); n != 0 {
		t.Fatalf("没有变化却运行了 %d 次", n)
	}
	a, b := filepath.Join(dir, "a.txt"), filepath.Join(dir, "sub", "b.txt")
	write(t, a, "1")
	write(t, filepath.Join(dir, ".hidden"), "x")
	poll(d, f)
	if n := len(runs(t, d, "watch")); n != 0 {
		t.Fatalf("还在变化时就运行了 %d 次", n)
	}
	write(t, b, "2")
	poll(d, f)
	if n := len(runs(t, d, "watch")); n != 0 {
		t.Fatalf("还在变化时就运行了 %d 次", n)
	}
	poll(d, f)
	list := runs(t, d, "watch")
	if len(list) != 1 || list[0].Trigger != task.ByWatch || list[0].Status != task.Succeeded {
		t.Fatalf("runs=%+v", list)
	}
	if got, want := stdout(t, d, list[0]), a+"\n"+b; got != want {
		t.Fatalf("payload=%q,期望 %q", got, want)
	}
	poll(d, f)
	poll(d, f)
	if n := len(runs(t, d, "watch")); n != 1 {
		t.Fatalf("没有新变化却又运行了,共 %d 次", n)
	}
}

// S10: 监视单个文件时,它出现、修改、删除都算变化;路径可以以 ~/ 开头。
func TestS10WatchSingleFileAndHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	f := clock.NewFake(epoch)
	d := quiet(t, f)
	path := filepath.Join(home, "inbox.md")
	watcher(t, d, "file", "~/inbox.md")

	write(t, path, "新的")
	poll(d, f)
	poll(d, f)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	poll(d, f)
	poll(d, f)
	list := runs(t, d, "file")
	if len(list) != 2 {
		t.Fatalf("出现和删除应各运行一次,实际 %d 次", len(list))
	}
	for _, r := range list {
		if got := stdout(t, d, r); got != path {
			t.Fatalf("payload=%q,期望 %q", got, path)
		}
	}
}

// S10: 任务自己在运行中改了监视的文件,不会因此再触发自己;暂停期间的变化在恢复后不补跑。
func TestS10WatchIgnoresOwnWritesAndPausedChanges(t *testing.T) {
	f := clock.NewFake(epoch)
	d := quiet(t, f)
	dir := t.TempDir()
	tk := command("self", "", "date >> '"+filepath.Join(dir, "log.txt")+"'")
	tk.Trigger = task.Trigger{Watch: []string{dir}}
	create(t, d, tk)

	write(t, filepath.Join(dir, "in.txt"), "1")
	poll(d, f)
	poll(d, f)
	for range 4 {
		poll(d, f)
	}
	if n := len(runs(t, d, "self")); n != 1 {
		t.Fatalf("任务写自己监视的目录后又触发了自己,共 %d 次", n)
	}

	if _, err := d.engine.SetPaused("self", true); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "while-paused.txt"), "2")
	poll(d, f)
	poll(d, f)
	if _, err := d.engine.SetPaused("self", false); err != nil {
		t.Fatal(err)
	}
	poll(d, f)
	poll(d, f)
	if n := len(runs(t, d, "self")); n != 1 {
		t.Fatalf("暂停期间的变化在恢复后补跑了,共 %d 次", n)
	}
}

// S10: 目录里的文件太多时不监视,也不运行;日志和任务信息说明原因,日志不在每次评估时重复。
func TestS10WatchTooManyFiles(t *testing.T) {
	old := maxWatchFiles
	maxWatchFiles = 3
	t.Cleanup(func() { maxWatchFiles = old })
	var logged []string
	f := clock.NewFake(epoch)
	d := quiet(t, f)
	d.engine.log = func(s string) { logged = append(logged, s) }
	dir := t.TempDir()
	for _, n := range []string{"1", "2", "3", "4"} {
		write(t, filepath.Join(dir, n), n)
	}
	watcher(t, d, "big", dir)
	write(t, filepath.Join(dir, "5"), "5")
	for range 4 {
		poll(d, f)
	}
	if n := len(runs(t, d, "big")); n != 0 {
		t.Fatalf("超过上限仍运行了 %d 次", n)
	}
	count := 0
	for _, s := range logged {
		if strings.Contains(s, "big") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("日志应只说一次,实际 %d 条: %q", count, logged)
	}
	if info, _ := d.engine.Task("big"); !strings.Contains(info.WatchError, "3") {
		t.Fatalf("任务信息里应说明监视暂停的原因,watch_error=%q", info.WatchError)
	}

	// 文件数降回上限以内后自动恢复:这次查看只取基准,之后的变化照常触发。
	for _, n := range []string{"4", "5"} {
		os.Remove(filepath.Join(dir, n))
	}
	poll(d, f)
	write(t, filepath.Join(dir, "1"), "changed")
	poll(d, f)
	poll(d, f)
	if n := len(runs(t, d, "big")); n != 1 {
		t.Fatalf("恢复后应运行一次,实际 %d 次", n)
	}
	if info, _ := d.engine.Task("big"); info.WatchError != "" {
		t.Fatalf("恢复后 watch_error 应为空,实际 %q", info.WatchError)
	}
}

// S10: 已经发现、还没运行的变化,遇到查看出错(超过上限)时丢掉;恢复后从新的基准开始,不运行。
func TestS10WatchErrorDropsPendingChanges(t *testing.T) {
	old := maxWatchFiles
	maxWatchFiles = 2
	t.Cleanup(func() { maxWatchFiles = old })
	f := clock.NewFake(epoch)
	d := quiet(t, f)
	dir := t.TempDir()
	watcher(t, d, "w", dir)
	write(t, filepath.Join(dir, "1"), "1")
	poll(d, f)
	write(t, filepath.Join(dir, "2"), "2")
	write(t, filepath.Join(dir, "3"), "3")
	for range 3 {
		poll(d, f)
	}
	// 文件数降回上限以内:从新的基准恢复,出错之前发现的变化和出错期间的变化都不运行。
	if err := os.Remove(filepath.Join(dir, "3")); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		poll(d, f)
	}
	if n := len(runs(t, d, "w")); n != 0 {
		t.Fatalf("查看出错后仍按已发现的变化运行了 %d 次", n)
	}
}

// S10: 监视的路径本身是指向目录的符号链接时,看它指向的目录;payload 里的路径仍以监视的路径开头。
func TestS10WatchSymlinkedRoot(t *testing.T) {
	f := clock.NewFake(epoch)
	d := quiet(t, f)
	target, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	watcher(t, d, "link", link)
	write(t, filepath.Join(target, "a.txt"), "1")
	poll(d, f)
	poll(d, f)
	list := runs(t, d, "link")
	if len(list) != 1 {
		t.Fatalf("符号链接指向的目录有变化,应运行一次,实际 %d 次", len(list))
	}
	if got, want := stdout(t, d, list[0]), filepath.Join(link, "a.txt"); got != want {
		t.Fatalf("payload=%q,期望 %q", got, want)
	}
}

// S10: 后台停止期间的变化不补跑;重启后从新的基准开始,之后的变化照常触发。
func TestS10WatchStartsFreshAfterRestart(t *testing.T) {
	f := clock.NewFake(epoch)
	home, dir := t.TempDir(), t.TempDir()
	d, err := Start(Options{Home: home, Listen: "127.0.0.1:0", Clock: f, Tick: 1 << 62})
	if err != nil {
		t.Fatal(err)
	}
	watcher(t, d, "w", dir)
	d.Close()

	write(t, filepath.Join(dir, "while-stopped.txt"), "1")
	d, err = Start(Options{Home: home, Listen: "127.0.0.1:0", Clock: f, Tick: 1 << 62})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	poll(d, f)
	poll(d, f)
	if n := len(runs(t, d, "w")); n != 0 {
		t.Fatalf("停机期间的变化补跑了 %d 次", n)
	}
	write(t, filepath.Join(dir, "after.txt"), "2")
	poll(d, f)
	poll(d, f)
	if n := len(runs(t, d, "w")); n != 1 {
		t.Fatalf("重启后的变化应运行一次,实际 %d 次", n)
	}
}

// S10: 改了监视的路径后,旧路径的变化不再触发,新路径的变化触发;删除任务后不再监视。
func TestS10WatchFollowsEditsAndDelete(t *testing.T) {
	f := clock.NewFake(epoch)
	d := quiet(t, f)
	oldDir, newDir := t.TempDir(), t.TempDir()
	watcher(t, d, "w", oldDir)
	tk := command("w", "", "printf %s {payload}")
	tk.Trigger = task.Trigger{Watch: []string{newDir}}
	if _, err := d.engine.UpdateTask("w", tk); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(oldDir, "a"), "1")
	poll(d, f)
	poll(d, f)
	if n := len(runs(t, d, "w")); n != 0 {
		t.Fatalf("旧路径的变化触发了 %d 次", n)
	}
	write(t, filepath.Join(newDir, "b"), "1")
	poll(d, f)
	poll(d, f)
	if n := len(runs(t, d, "w")); n != 1 {
		t.Fatalf("新路径的变化应运行一次,实际 %d 次", n)
	}
	if err := d.engine.DeleteTask("w"); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.engine.watches["w"]; ok {
		t.Fatal("删除任务后仍在监视")
	}
}

// S10: 交给 {payload} 的路径最多 1000 条,多出的只给个数。
func TestS10WatchPayloadLimit(t *testing.T) {
	var paths []string
	for i := range maxPayloadPaths + 5 {
		paths = append(paths, fmt.Sprintf("/d/%04d", i))
	}
	lines := strings.Split(string(payloadOf(paths)), "\n")
	if len(lines) != maxPayloadPaths+1 || lines[maxPayloadPaths-1] != "/d/0999" || !strings.Contains(lines[maxPayloadPaths], "5") {
		t.Fatalf("共 %d 行,最后两行 %q", len(lines), lines[len(lines)-2:])
	}
}

// S10: 监视的目录读不了时不运行,任务信息里说明原因;能读之后恢复,原因清空。
func TestS10WatchUnreadableRootShowsError(t *testing.T) {
	f := clock.NewFake(epoch)
	d := quiet(t, f)
	if os.Geteuid() == 0 {
		t.Skip("root 读得了权限为 0 的目录")
	}
	dir := t.TempDir()
	watcher(t, d, "w", dir)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	poll(d, f)
	if info, _ := d.engine.Task("w"); info.WatchError == "" {
		t.Fatal("目录读不了时 watch_error 应说明原因")
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	poll(d, f)
	if info, _ := d.engine.Task("w"); info.WatchError != "" {
		t.Fatalf("能读之后 watch_error 应清空,实际 %q", info.WatchError)
	}
	write(t, filepath.Join(dir, "a"), "1")
	poll(d, f)
	poll(d, f)
	if n := len(runs(t, d, "w")); n != 1 {
		t.Fatalf("恢复后的变化应运行一次,实际 %d 次", n)
	}
}
