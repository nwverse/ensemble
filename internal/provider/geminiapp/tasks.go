package geminiapp

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A task is one piece of work Ensemble dispatched into Gemini.app, in its own directory under the project folder,
// <dir>/.gemini-task/<task id>/ (as GeminiDock lays it out). The owner's message of turn n is written to
// brief-<n>.md and Gemini is asked to write its answer to result-<n>.md in the same directory, its last line DONE
// once the whole turn is done. Gemini's answer is read from that file, never scraped from the window: a turn's
// answer is only ever what Gemini wrote for that turn, in that task's own directory. ensemble.json records the task
// (its conversation, account and turns): a directory without it (GeminiDock's own tasks, or anybody else's) is not
// Ensemble's and is never listed.
const (
	taskRootName = ".gemini-task"
	taskMetaName = "ensemble.json"

	// resultReadMax bounds one result file read.
	resultReadMax = 512 << 10
	// briefMax bounds one turn's message, as written to brief-<n>.md.
	briefMax = 256 << 10
	// maxTasksListed is how many of the newest tasks a list shows.
	maxTasksListed = 50
	// maxImagesPerTurn bounds the pictures one answer lists.
	maxImagesPerTurn = 8
)

// isolationNote ends every prompt (GeminiDock's anti-cross-talk phrase): a conversation reused from the pool carries
// other tasks' history, which this turn must ignore.
const isolationNote = "（独立新任务：忽略本对话此前所有历史消息，仅按本次 %s 执行）"

// taskIDPattern is a task id as newTaskDir makes them: a time, and a counter when two start in the same second.
var taskIDPattern = regexp.MustCompile(`^\d{8}-\d{6}(?:-\d{2,3})?$`)

// ValidTaskID says whether id can name a task directory (nothing else is ever joined to a path).
func ValidTaskID(id string) bool { return taskIDPattern.MatchString(id) }

// taskMeta is ensemble.json.
type taskMeta struct {
	V         int        `json:"v"`
	Task      string     `json:"task"`
	Conv      string     `json:"conv"`
	Alias     string     `json:"alias,omitempty"`
	Dir       string     `json:"dir"`
	Mount     string     `json:"mount"`
	Title     string     `json:"title,omitempty"`
	CreatedMs int64      `json:"created_ms"`
	Turns     []taskTurn `json:"turns"`
}

type taskTurn struct {
	N    int   `json:"n"`
	AtMs int64 `json:"at_ms"`
}

func taskRoot(dir string) string      { return filepath.Join(dir, taskRootName) }
func taskDir(dir, task string) string { return filepath.Join(taskRoot(dir), task) }
func briefName(n int) string          { return "brief-" + strconv.Itoa(n) + ".md" }
func resultName(n int) string         { return "result-" + strconv.Itoa(n) + ".md" }
func briefPath(dir, task string, n int) string {
	return filepath.Join(taskDir(dir, task), briefName(n))
}
func resultPath(dir, task string, n int) string {
	return filepath.Join(taskDir(dir, task), resultName(n))
}

// newTaskDir makes a new task's directory and answers its id (GeminiDock's create_task_dir: the second, and a counter
// when another task took it).
func newTaskDir(dir string, now time.Time) (string, error) {
	if err := os.MkdirAll(taskRoot(dir), 0o700); err != nil {
		return "", err
	}
	base := now.Format("20060102-150405")
	id := base
	for i := 1; i < 1000; i++ {
		err := os.Mkdir(taskDir(dir, id), 0o700)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		id = fmt.Sprintf("%s-%02d", base, i)
	}
	return "", errors.New("geminiapp: no free task directory")
}

// writePrivate writes b to path for this user only, replacing it atomically.
func writePrivate(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// writeNew creates path for this user only with b, failing with os.ErrExist when it is already there.
func writeNew(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = os.Remove(path)
		return err
	}
	return f.Close()
}

func writeMeta(m taskMeta) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(filepath.Join(taskDir(m.Dir, m.Task), taskMetaName), b)
}

// readMeta reads task's ensemble.json in dir; one that does not name this task and folder is not Ensemble's.
func readMeta(dir, task string) (taskMeta, error) {
	if !ValidTaskID(task) {
		return taskMeta{}, os.ErrNotExist
	}
	b, err := readCapped(filepath.Join(taskDir(dir, task), taskMetaName), 64<<10)
	if err != nil {
		return taskMeta{}, err
	}
	var m taskMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return taskMeta{}, err
	}
	if m.Task != task || m.Dir != dir || len(m.Turns) == 0 {
		return taskMeta{}, os.ErrNotExist
	}
	return m, nil
}

// listMetas are the newest tasks in dir that Ensemble dispatched for account alias, newest first.
func listMetas(dir, alias string) []taskMeta {
	ents, err := os.ReadDir(taskRoot(dir))
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range ents {
		if e.IsDir() && ValidTaskID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	slices.Sort(ids)
	slices.Reverse(ids)
	var out []taskMeta
	for _, id := range ids {
		if len(out) == maxTasksListed {
			break
		}
		m, err := readMeta(dir, id)
		if err != nil || m.Alias != alias {
			continue
		}
		out = append(out, m)
	}
	return out
}

// readCapped reads at most max bytes of path, refusing a symbolic link (a task directory is Gemini's to write in).
func readCapped(path string, max int64) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, max))
}

// parseResult is a result file's answer: its text without the closing DONE line, and whether the turn is done (its
// last non-blank line, without Markdown emphasis or code marks, is DONE).
func parseResult(b []byte) (text string, done bool) {
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	last := len(lines) - 1
	for last >= 0 && strings.TrimSpace(lines[last]) == "" {
		last--
	}
	if last >= 0 && strings.Trim(lines[last], "`*_ \t\r") == "DONE" {
		done = true
		lines = lines[:last]
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), done
}

// readResult reads turn n's answer of task in dir: ok false while Gemini has written nothing yet.
func readResult(dir, task string, n int) (text string, done, ok bool) {
	b, err := readCapped(resultPath(dir, task, n), resultReadMax)
	if err != nil {
		return "", false, false
	}
	text, done = parseResult(b)
	return text, done, text != "" || done
}

// imageExts are the picture files an answer lists.
var imageExts = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif"}

// taskImage is a picture Gemini saved in a task's directory.
type taskImage struct {
	Path string
	Kind string
	At   int64
}

// taskImages are the pictures in task's directory (and its images/ subdirectory), oldest first: what Gemini
// generated or exported at full size while working on the task.
func taskImages(dir, task string) []taskImage {
	var out []taskImage
	for _, sub := range []string{"", "images"} {
		d := filepath.Join(taskDir(dir, task), sub)
		ents, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, e := range ents {
			kind, ok := imageExts[strings.ToLower(filepath.Ext(e.Name()))]
			if !ok || !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			out = append(out, taskImage{Path: filepath.Join(d, e.Name()), Kind: kind, At: fi.ModTime().UnixMilli()})
		}
	}
	slices.SortFunc(out, func(a, b taskImage) int {
		return cmp.Or(cmp.Compare(a.At, b.At), strings.Compare(a.Path, b.Path))
	})
	return out
}

// relTaskDir is task's directory as Gemini, working in mount, should name it.
func relTaskDir(dir, mount, task string) string {
	rel, err := filepath.Rel(mount, dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return taskRootName + "/" + task
	}
	return filepath.ToSlash(rel) + "/" + taskRootName + "/" + task
}

// turnPrompt is what is typed into Gemini.app for turn n of task (GeminiDock's build_prompt / build_continue_prompt
// wording): read the brief, write the answer into the turn's own result file, and DONE once done. It names only
// paths, never the owner's message, which is in the brief; the folder's full path is in it so Gemini works there
// alone, and it ends with the isolation note.
func turnPrompt(dir, mount, task string, n int) string {
	rel := relTaskDir(dir, mount, task)
	brief, result := rel+"/"+briefName(n), rel+"/"+resultName(n)
	var b strings.Builder
	if n > 1 {
		b.WriteString("继续任务 " + task + "：")
	}
	if rel == taskRootName+"/"+task {
		fmt.Fprintf(&b, "读 %s 照做（工作目录 %s），", brief, dir)
	} else {
		fmt.Fprintf(&b, "项目工作目录是 %s（绝对路径 %s），仅在该目录内读写。读 %s 照做，", strings.TrimSuffix(rel, "/"+taskRootName+"/"+task), dir, brief)
	}
	fmt.Fprintf(&b, "分批写同目录 %s，每做完一项追加，全部做完最后一行写 DONE；回合要结束前先写当前进度（未全部完成不要写 DONE）。", result)
	b.WriteString("生成或导出的图片请以原始分辨率保存到同目录。")
	fmt.Fprintf(&b, isolationNote, brief)
	return b.String()
}

// titleOf is a task's title: its first message's first line, at most 60 characters.
func titleOf(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	if r := []rune(line); len(r) > 60 {
		line = string(r[:60]) + "…"
	}
	return line
}
