package daemon

import (
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"bugu/internal/exec"
	"bugu/internal/i18n"
	"bugu/internal/task"
)

// 文件变化触发(S10,决策记录 0021):每次评估时查看监视的路径,和上一次对比。
// 有变化先记下,安静 watchQuiet 之后才运行,免得文件写到一半就开始。
// 任务运行结束后重新取一次基准,运行期间的变化(包括任务自己写的)不触发。

// maxWatchFiles 是一个任务监视的文件总数上限,超过时不监视。变量是为了让测试改小。
var maxWatchFiles = 10000

// watchQuiet 是最后一次发现变化之后要等的时长。评估间隔默认 15 秒,所以通常是下一次评估时运行。
const watchQuiet = 10 * time.Second

// maxPayloadPaths 是交给 {payload} 的路径条数上限,多出的只给个数。
const maxPayloadPaths = 1000

// stamp 是一个文件在某次查看时的样子,大小或修改时间变了就算修改。
type stamp struct {
	size int64
	mod  time.Time
}

type watchState struct {
	paths   []string
	base    map[string]stamp // nil 表示还没有取到基准
	pending map[string]bool  // 已经发现、还没运行的变化
	last    time.Time        // 最后一次发现变化的时间
	err     string           // 最近一次查看出错的原因,正常时为空;接口的 watch_error 和日志去重都用它
	runs    int              // 运行结束取基准的次数;锁外查看期间它变了,那次查看的结果作废
}

// snapshot 查看 paths:文件记它自己,目录递归记下面的文件,跳过以 . 开头的文件和目录。
// 不存在的路径没有文件,出现时算新增。
func snapshot(paths []string) (map[string]stamp, error) {
	files := map[string]stamp{}
	for _, p := range paths {
		root, err := exec.ExpandHome(p)
		if err != nil {
			return nil, err
		}
		// 路径本身是符号链接(比如 macOS 的 /tmp)时看它指向的地方;下面的符号链接不跟随。
		// 记下的路径仍以用户写的路径开头。
		target, err := filepath.EvalSymlinks(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		err = filepath.WalkDir(target, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) || path != target {
					return nil // 不存在,或下面某个目录读不了:当作没有文件
				}
				return err
			}
			if path != target && strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			if len(files) >= maxWatchFiles {
				return i18n.Errorf("监视的文件超过 %d 个,请换一个范围更小的目录", maxWatchFiles)
			}
			rel, _ := filepath.Rel(target, path)
			files[filepath.Join(root, rel)] = stamp{info.Size(), info.ModTime()}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// rewatch 重新取基准,丢掉还没运行的变化。只在新建、修改、暂停或恢复任务时调用,
// 这时在锁内查看一次,免得刚建好任务就放进去的文件被当成基准。调用者持有锁。
func (e *engine) rewatch(t task.Task) {
	if len(t.Trigger.Watch) == 0 || t.Paused {
		delete(e.watches, t.Name)
		return
	}
	ws := &watchState{paths: slices.Clone(t.Trigger.Watch), pending: map[string]bool{}}
	if old := e.watches[t.Name]; old != nil {
		ws.err = old.err
	}
	e.watches[t.Name] = ws
	files, err := snapshot(ws.paths)
	e.compare(t.Name, ws, files, err)
}

// compare 把一次查看的结果和基准对比,返回新发现的变化,并以这次的结果为新的基准。
// 还没有基准时只取基准;查看出错时记日志(同样的错误只记一次),丢掉基准和已发现的变化,返回 false。调用者持有锁。
func (e *engine) compare(name string, ws *watchState, files map[string]stamp, err error) ([]string, bool) {
	if err != nil {
		if msg := err.Error(); msg != ws.err {
			ws.err = msg
			e.log(i18n.T("任务 %s 的文件监视暂停: %v", name, err))
		}
		ws.base, ws.pending = nil, map[string]bool{} // 恢复后从新的基准开始
		return nil, false
	}
	ws.err = ""
	if ws.base == nil {
		ws.base = files
		return nil, true
	}
	var changed []string
	for path, s := range files {
		if old, ok := ws.base[path]; !ok || old != s {
			changed = append(changed, path)
		}
	}
	for path := range ws.base {
		if _, ok := files[path]; !ok {
			changed = append(changed, path)
		}
	}
	ws.base = files
	return changed, true
}

// pollWatches 在每次评估之后查看各任务监视的路径,变化安静下来之后运行一次。
// 遍历目录可能很慢,所以只在锁内挑出要看的任务和记结果,查看本身在锁外进行。
func (e *engine) pollWatches(tasks []task.Task) {
	type job struct {
		t     task.Task
		ws    *watchState
		runs  int
		files map[string]stamp
		err   error
	}
	var jobs []*job
	e.mu.Lock()
	keep := map[string]bool{}
	for _, t := range tasks {
		if len(t.Trigger.Watch) == 0 || t.Paused {
			continue
		}
		keep[t.Name] = true
		ws := e.watches[t.Name]
		if ws == nil || !slices.Equal(ws.paths, t.Trigger.Watch) {
			// 不经接口改了任务文件,或后台刚启动:这次查看只取基准,停机期间的变化不补跑。
			ws = &watchState{paths: slices.Clone(t.Trigger.Watch), pending: map[string]bool{}}
			e.watches[t.Name] = ws
		}
		if _, busy := e.running[t.Name]; !busy { // 运行中的不看,结束时会重新取基准
			jobs = append(jobs, &job{t: t, ws: ws, runs: ws.runs})
		}
	}
	for name := range e.watches {
		if !keep[name] {
			delete(e.watches, name)
		}
	}
	e.mu.Unlock()

	for _, j := range jobs {
		j.files, j.err = snapshot(j.ws.paths)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.clock.Now()
	for _, j := range jobs {
		_, busy := e.running[j.t.Name]
		if e.watches[j.t.Name] != j.ws || busy || j.ws.runs != j.runs {
			continue // 查看期间任务被改、删、暂停,开始了运行,或者跑完了一次
		}
		ws := j.ws
		changed, ok := e.compare(j.t.Name, ws, j.files, j.err)
		if !ok {
			continue
		}
		if len(changed) > 0 {
			for _, p := range changed {
				ws.pending[p] = true
			}
			ws.last = now
			continue
		}
		if len(ws.pending) == 0 || now.Sub(ws.last) < watchQuiet {
			continue
		}
		paths := slices.Sorted(maps.Keys(ws.pending))
		ws.pending = map[string]bool{}
		if _, err := e.start(j.t, task.ByWatch, time.Time{}, "", "", payloadOf(paths)); err != nil {
			e.log(i18n.T("任务 %s 启动失败: %v", j.t.Name, err))
		}
	}
}

// payloadOf 把变化的路径每行一个交给步骤。
func payloadOf(paths []string) []byte {
	more := len(paths) - maxPayloadPaths
	if more > 0 {
		paths = append(paths[:maxPayloadPaths:maxPayloadPaths], i18n.T("……另有 %d 个文件", more))
	}
	return []byte(strings.Join(paths, "\n"))
}

// afterRun 在任务运行结束后重新取基准,运行期间的变化(包括任务自己写的)不触发。
// 查看在锁外进行;拿到锁之后再记下结果。
func (e *engine) afterRun(t task.Task) {
	if len(t.Trigger.Watch) == 0 {
		return
	}
	files, err := snapshot(t.Trigger.Watch)
	e.mu.Lock()
	defer e.mu.Unlock()
	ws := e.watches[t.Name]
	if ws == nil {
		return
	}
	ws.pending, ws.base = map[string]bool{}, nil
	ws.runs++
	if slices.Equal(ws.paths, t.Trigger.Watch) {
		e.compare(t.Name, ws, files, err)
	} // 运行期间改了监视的路径:留到下一次评估时取基准
}
