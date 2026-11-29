//go:build darwin || linux

package daemon

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"bugu/internal/clock"
	"bugu/internal/store"
	"bugu/internal/task"
)

// post 向后台发一个不带令牌的 POST,返回状态码和解出的运行记录。
func post(t *testing.T, d *Daemon, path, body string, header ...string) (int, task.Run) {
	t.Helper()
	req, _ := http.NewRequest("POST", "http://"+d.Addr()+path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var r task.Run
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, r
}

func hookPath(t *testing.T, d *Daemon, name string) string {
	t.Helper()
	info, err := d.engine.Task(name)
	if err != nil {
		t.Fatal(err)
	}
	return info.WebhookPath
}

var hookPattern = regexp.MustCompile(`^/hooks/[0-9a-f]{64}$`)

// S10: 只开启 webhook 的任务不按时间触发;向它的网址 POST 不需要令牌,运行一次,
// 请求体作为 {payload} 交给步骤,在脚本命令里不被 shell 解释。
func TestS10WebhookTriggersRunWithPayload(t *testing.T) {
	f := clock.NewFake(epoch)
	d := start(t, t.TempDir(), f)
	tk := command("hook", "", "printf %s {payload}")
	tk.Trigger = task.Trigger{Webhook: true}
	create(t, d, tk)

	info, _ := d.engine.Task("hook")
	if !hookPattern.MatchString(info.WebhookPath) || !info.NextRun.IsZero() {
		t.Fatalf("webhook_path=%q next_run=%v", info.WebhookPath, info.NextRun)
	}
	advance(d, f, at(13, 0, 0))
	if n := len(runs(t, d, "hook")); n != 0 {
		t.Fatalf("只有 webhook 的任务按时间触发了 %d 次", n)
	}

	body := `{"msg":"it's; $(touch pwned) \"x\""}`
	status, r := post(t, d, info.WebhookPath, body)
	if status != http.StatusOK || r.Trigger != task.ByWebhook {
		t.Fatalf("status=%d run=%+v", status, r)
	}
	d.Wait()
	list := runs(t, d, "hook")
	if len(list) != 1 || list[0].Status != task.Succeeded || list[0].Trigger != task.ByWebhook {
		t.Fatalf("runs=%+v", list)
	}
	if logs, _ := d.engine.Logs(list[0].ID); logs.Stdout != body {
		t.Fatalf("stdout=%q,期望原样的请求体", logs.Stdout)
	}

	if status, _ := post(t, d, "/hooks/"+strings.Repeat("0", 64), body); status != http.StatusNotFound {
		t.Fatalf("未知密钥: status=%d", status)
	}
	if code := get(t, "http://"+d.Addr()+info.WebhookPath, ""); code == http.StatusOK {
		t.Fatal("GET 不应触发")
	}
	if n := len(runs(t, d, "hook")); n != 1 {
		t.Fatalf("未知密钥或 GET 触发了运行,共 %d 次", n)
	}
}

// S10: 修改任务时开关不变密钥就不变,重启后也不变;关闭再开启换新密钥,旧网址失效;删除任务后网址失效。
func TestS10WebhookSecretLifecycle(t *testing.T) {
	f := clock.NewFake(epoch)
	home := t.TempDir()
	d := start(t, home, f)
	tk := command("both", "0 2 * * *", "echo hi")
	tk.Trigger.Webhook = true
	create(t, d, tk)
	first := hookPath(t, d, "both")
	if !hookPattern.MatchString(first) {
		t.Fatalf("webhook_path=%q", first)
	}
	if info, _ := d.engine.Task("both"); !info.NextRun.Equal(at(11, 2, 0)) {
		t.Fatalf("和 cron 并存时仍按时间触发: next_run=%v", info.NextRun)
	}

	tk.Steps[0].Script.Command = "echo changed"
	if _, err := d.engine.UpdateTask("both", tk); err != nil {
		t.Fatal(err)
	}
	if got := hookPath(t, d, "both"); got != first {
		t.Fatalf("开关没变却换了密钥: %q → %q", first, got)
	}
	d.Close()
	d = start(t, home, f)
	if got := hookPath(t, d, "both"); got != first {
		t.Fatalf("重启后密钥变了: %q → %q", first, got)
	}

	tk.Trigger.Webhook = false
	if _, err := d.engine.UpdateTask("both", tk); err != nil {
		t.Fatal(err)
	}
	if got := hookPath(t, d, "both"); got != "" {
		t.Fatalf("关闭后仍有网址 %q", got)
	}
	if status, _ := post(t, d, first, ""); status != http.StatusNotFound {
		t.Fatalf("关闭后旧网址: status=%d", status)
	}
	tk.Trigger.Webhook = true
	if _, err := d.engine.UpdateTask("both", tk); err != nil {
		t.Fatal(err)
	}
	second := hookPath(t, d, "both")
	if !hookPattern.MatchString(second) || second == first {
		t.Fatalf("重新开启后应换新密钥: %q → %q", first, second)
	}
	if status, _ := post(t, d, first, ""); status != http.StatusNotFound {
		t.Fatalf("重新开启后旧网址: status=%d", status)
	}

	if err := d.engine.DeleteTask("both"); err != nil {
		t.Fatal(err)
	}
	if status, _ := post(t, d, second, ""); status != http.StatusNotFound {
		t.Fatalf("删除任务后: status=%d", status)
	}
	create(t, d, tk) // 同名任务重新建出来,拿到的是新网址
	if got := hookPath(t, d, "both"); got == second || !hookPattern.MatchString(got) {
		t.Fatalf("重建后的网址 %q", got)
	}
}

// S10/S5/C8: 暂停的任务不运行;上一次没结束时记为跳过;请求体超过上限不运行;
// 带同一个 Idempotency-Key 重发得到同一次运行。
func TestS10WebhookPausedBusyLimitAndRetry(t *testing.T) {
	f := clock.NewFake(epoch)
	d := start(t, t.TempDir(), f)
	gate, release := fifo(t)
	tk := command("slow", "", "cat "+gate)
	tk.Trigger = task.Trigger{Webhook: true}
	create(t, d, tk)
	path := hookPath(t, d, "slow")

	if _, err := d.engine.SetPaused("slow", true); err != nil {
		t.Fatal(err)
	}
	if status, _ := post(t, d, path, "x"); status != http.StatusConflict {
		t.Fatalf("暂停时: status=%d", status)
	}
	if _, err := d.engine.SetPaused("slow", false); err != nil {
		t.Fatal(err)
	}
	if status, _ := post(t, d, path, strings.Repeat("x", 64<<10+1)); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限: status=%d", status)
	}
	if n := len(runs(t, d, "slow")); n != 0 {
		t.Fatalf("暂停或超限时建了 %d 次运行", n)
	}

	_, first := post(t, d, path, "a", "Idempotency-Key", "delivery-1")
	_, again := post(t, d, path, "a", "Idempotency-Key", "delivery-1")
	if first.ID == "" || again.ID != first.ID || first.Status != task.Running {
		t.Fatalf("重发: first=%+v again=%+v", first, again)
	}
	status, busy := post(t, d, path, "b", "Idempotency-Key", "delivery-2")
	if status != http.StatusOK || busy.Status != task.Skipped || !strings.Contains(busy.Note, first.ID) {
		t.Fatalf("运行中再触发: status=%d run=%+v", status, busy)
	}
	if _, resent := post(t, d, path, "b", "Idempotency-Key", "delivery-2"); resent.ID != busy.ID {
		t.Fatalf("重发被跳过的那次又建了一次运行: %+v", resent)
	}
	release()
	d.Wait()
	if n := len(runs(t, d, "slow")); n != 2 {
		t.Fatalf("共 %d 次运行,期望一次运行加一次跳过", n)
	}
}

// S10(决策记录 0020):webhook 网址只能触发,不能读数据。重发时的响应也只有编号、状态、来源和说明,
// 不带输出摘要、命令、产物这些运行结果。同一个幂等标识发给另一个任务的网址,是那个任务自己的一次运行。
func TestS10WebhookResponseCarriesNoResults(t *testing.T) {
	f := clock.NewFake(epoch)
	d := start(t, t.TempDir(), f)
	for _, name := range []string{"secret", "other"} {
		tk := command(name, "", "echo private-data")
		tk.Trigger = task.Trigger{Webhook: true}
		create(t, d, tk)
	}
	path := hookPath(t, d, "secret")
	raw := func(path string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("POST", "http://"+d.Addr()+path, strings.NewReader(""))
		req.Header.Set("Idempotency-Key", "k")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		m := map[string]any{}
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	first := raw(path)
	d.Wait()
	again := raw(path)
	if again["id"] != first["id"] || again["status"] != string(task.Succeeded) || again["trigger"] != task.ByWebhook {
		t.Fatalf("重发: %v", again)
	}
	for k := range again {
		if k != "id" && k != "status" && k != "trigger" && k != "note" {
			t.Errorf("响应里不该有 %q: %v", k, again)
		}
	}
	other := raw(hookPath(t, d, "other"))
	d.Wait()
	if other["id"] == first["id"] {
		t.Fatalf("同一个标识跨任务去重了: %v", other)
	}
}

// S10:密钥和任务的开关对不上时(某次写入失败,或 webhooks.json 单独丢失、恢复),后台启动时纠正:
// 开着 webhook 却没有密钥的补一个,任务不在或已关闭 webhook 的密钥删掉,旧网址失效。
func TestS10WebhookSecretsReconciledAtStart(t *testing.T) {
	f := clock.NewFake(epoch)
	home := t.TempDir()
	d := start(t, home, f)
	on := command("on", "", "true")
	on.Trigger = task.Trigger{Webhook: true}
	create(t, d, on)
	create(t, d, command("off", "0 2 * * *", "true"))
	d.Close()

	st, err := store.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Repeat("a", 64)
	if err := st.SaveWebhooks(map[string]string{"off": stale, "gone": strings.Repeat("b", 64)}); err != nil {
		t.Fatal(err)
	}

	d = start(t, home, f)
	if got := hookPath(t, d, "on"); !hookPattern.MatchString(got) {
		t.Fatalf("开着 webhook 的任务没有补上网址: %q", got)
	}
	if status, _ := post(t, d, "/hooks/"+stale, ""); status != http.StatusNotFound {
		t.Fatalf("关闭了 webhook 的任务的旧密钥: status=%d", status)
	}
	saved, err := st.LoadWebhooks()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := saved["on"]; !ok || len(saved) != 1 {
		t.Fatalf("webhooks.json=%v,期望只有 on", saved)
	}
}

// S10/C8:保存密钥失败后,原样重新提交同一个任务定义会补上密钥。
func TestS10ResubmittingRepairsMissingSecret(t *testing.T) {
	f := clock.NewFake(epoch)
	d := start(t, t.TempDir(), f)
	tk := command("again", "", "true")
	tk.Trigger = task.Trigger{Webhook: true}
	create(t, d, tk)
	d.engine.mu.Lock()
	err := d.engine.syncHook("again", false) // 等同于创建时密钥没能保存
	d.engine.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	info, err := d.engine.CreateTask(tk)
	if err != nil || !hookPattern.MatchString(info.WebhookPath) {
		t.Fatalf("重新提交后 webhook_path=%q err=%v", info.WebhookPath, err)
	}
}
