package daemon

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"maps"
	"time"

	"bugu/internal/api"
	"bugu/internal/i18n"
	"bugu/internal/store"
	"bugu/internal/task"
)

// webhook 触发(S10,决策记录 0020):开启了的任务有一个带随机密钥的网址,向它 POST 就运行一次。
// 密钥只在 webhooks.json 里,不写进任务定义;关闭后再开启会换一个新的,旧网址随之失效。

// syncHook 让任务的密钥和开关一致:开启而还没有密钥时生成一个,关闭时删除。开关没变时密钥不变。
// 调用者持有锁。
func (e *engine) syncHook(name string, on bool) error {
	_, has := e.hooks[name]
	if on == has {
		return nil
	}
	next := maps.Clone(e.hooks)
	if on {
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return err
		}
		next[name] = hex.EncodeToString(raw[:])
	} else {
		delete(next, name)
	}
	if err := e.store.SaveWebhooks(next); err != nil {
		return err
	}
	e.hooks = next
	return nil
}

// reconcileHooks 在启动时让密钥和任务的开关一致:某次写入失败,或者 webhooks.json 单独丢失、恢复,
// 都可能让两者对不上。任务不在或关闭了 webhook 的密钥删掉,开着却没有密钥的补一个。
func (e *engine) reconcileHooks() error {
	tasks, err := e.store.ListTasks()
	if err != nil {
		return err
	}
	on := map[string]bool{}
	for _, t := range tasks {
		if t.Trigger.Webhook {
			on[t.Name] = true
		}
	}
	for name := range e.hooks {
		if !on[name] {
			if err := e.syncHook(name, false); err != nil {
				return err
			}
		}
	}
	for name := range on {
		if err := e.syncHook(name, true); err != nil {
			return err
		}
	}
	return nil
}

// Hook 处理一次 webhook 触发:找到密钥对应的任务,把请求体交给它运行一次。
// 上一次还没结束时和定时触发一样记为跳过(S5);暂停的任务不运行,报冲突。
// key 是发送方给的幂等标识,只在同一个任务里去重(C8)。
func (e *engine) Hook(secret string, payload []byte, key string) (task.Run, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	name := ""
	for n, s := range e.hooks {
		// 逐个比较完,不因为先找到而提前返回。
		if subtle.ConstantTimeCompare([]byte(s), []byte(secret)) == 1 {
			name = n
		}
	}
	notFound := api.Wrap(api.CodeNotFound, i18n.Errorf("没有这个 webhook:网址不对,或者任务已经关闭了 webhook 触发、已被删除"))
	if name == "" {
		return task.Run{}, notFound
	}
	if key != "" {
		key = "webhook/" + name + "/" + key
		if id, ok := e.keys[key]; ok {
			return e.store.LoadRun(id)
		}
	}
	t, err := e.store.LoadTask(name)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !t.Trigger.Webhook) {
		return task.Run{}, notFound
	} else if err != nil {
		return task.Run{}, err
	}
	if t.Paused {
		return task.Run{}, api.Wrap(api.CodeConflict, i18n.Errorf("任务 %s 已暂停,恢复之后 webhook 才会触发", name))
	}
	if payload == nil {
		payload = []byte{}
	}
	return e.start(t, task.ByWebhook, time.Time{}, "", key, payload)
}
