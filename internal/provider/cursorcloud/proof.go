package cursorcloud

import (
	"context"
	"crypto/rand"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/web"
)

// Proof ties one launch to the evidence it must leave behind. Artifacts belong
// to the agent and survive runs, so the tag goes into every evidence file name.
type Proof struct {
	Tag string `json:"tag"`
	Run string `json:"run,omitempty"` // empty until Cursor confirms the launch
}

func NewProofTag() string { return strings.ToLower(rand.Text()[:12]) }

var proofTagRe = regexp.MustCompile(`^[a-z2-7]{12}$`)

// ValidProofTag says tag has NewProofTag's form.
func ValidProofTag(tag string) bool { return proofTagRe.MatchString(tag) }

const proofLine = "ENSEMBLE_E2E"

// ProofRequest is appended to a task. It relies on Cursor's own desktop,
// recorder and artifact storage and asks for no other capture tool.
func ProofRequest(tag string) string {
	return fmt.Sprintf(`

【端到端验证要求 · 编号 %[1]s】
完成上面的任务后，在这台云电脑上验证改动，再结束本轮。
1. 运行改动后的应用或命令，像用户一样走完受影响的主要流程。单元测试、构建通过或阅读代码不能代替这一步。
2. 用自带的桌面、浏览器和录屏能力留证。有交互就录一段短视频，静态结果就截图。只录与改动有关的画面，使用测试数据，不得出现密钥、令牌、登录态、个人信息或主机名。不要为此安装第三方录屏工具。
3. 证据必须在本轮新生成，保存为本任务的制品（artifacts 目录），文件名以 e2e-%[1]s- 开头，例如 e2e-%[1]s-after.png。不要给旧文件改名充数。
4. 把改动推到本任务的分支，并更新到同一个草稿 PR。已有 PR 就更新它，没有就开一个草稿。不要合并、转为正式、发布、部署、强推或另开第二个 PR。
5. 在 PR 描述里写明环境、运行命令、操作步骤、预期、实际结果、证据文件名和没测的部分，保留描述里已有的内容。
6. 验证失败先修复再重新验证。仍然失败或环境跑不起来时如实写明，不能写成通过。
最终回复的最后单独占一行，写 %[2]s %[1]s 加一个结果词。全部走通且有本轮证据写 PASS，验证未通过写 FAIL，无法验证写 BLOCKED。`, tag, proofLine)
}

// FirstRun finds the run a launch started when its answer was lost. Creation
// always starts one run, so a complete list with a single run proves it. With
// more, it only reports that the newest run is a later one.
func (a *Adapter) FirstRun(ctx context.Context, key, id string) (run string, followed bool) {
	if !agentID(id) {
		return "", false
	}
	m, err := a.read(ctx, key, "/v1/agents/"+id+"/runs?limit=2")
	if err != nil {
		return "", false
	}
	items, err := records(m)
	if err != nil {
		return "", false
	}
	for _, item := range items {
		if !runID(field(item, "id")) || field(item, "agentId") != id {
			return "", false
		}
	}
	switch {
	case len(items) == 2 && items[0]["id"] != items[1]["id"]:
		return "", true
	case len(items) == 1 && field(m, "nextCursor") == "":
		return field(items[0], "id"), false
	}
	return "", false
}

// reported reads the verdict only from the last line of this run's own reply.
func reported(result, tag string) string {
	lines := strings.Split(strings.TrimSpace(result), "\n")
	f := strings.Fields(strings.Trim(strings.TrimSpace(lines[len(lines)-1]), "`*"))
	if len(f) == 3 && f[0] == proofLine && f[1] == tag {
		return f[2]
	}
	return ""
}

// judgeProof fails closed. Only a finished run that is still the launched one,
// with tagged media written since it started and its own PASS, reads as reported.
// That is the agent's claim plus the presence of media. Nobody looked inside.
func judgeProof(r provider.CloudReport, p Proof, result string, artifacts map[string]any) string {
	switch {
	case p.Tag == "" || p.Run == "":
		return provider.ProofUntracked
	case r.RunID != p.Run:
		return provider.ProofOtherRun
	case running(r.RunStatus):
		return provider.ProofRunning
	case r.RunStatus != "FINISHED":
		return provider.ProofUnfinished
	}
	said := reported(result, p.Tag)
	switch said {
	case "FAIL":
		return provider.ProofFailed
	case "BLOCKED":
		return provider.ProofBlocked
	}
	if r.Artifacts == nil || r.RunStartMs <= 0 {
		return provider.ProofUnavailable
	}
	fresh := false
	for _, item := range web.Records(artifacts["items"]) {
		name := strings.ToLower(path.Base(field(item, "path")))
		size, _ := web.Integer(item["sizeBytes"])
		if size > 0 && mediaKind(name) != "" && strings.HasPrefix(name, "e2e-"+p.Tag+"-") && timestamp(field(item, "updatedAt")) >= r.RunStartMs {
			fresh = true
			break
		}
	}
	switch {
	case !fresh && r.Artifacts.OlderMedia > 0 && r.Artifacts.OlderMedia == r.Artifacts.Images+r.Artifacts.Videos:
		return provider.ProofStale
	case !fresh:
		return provider.ProofMissing
	case said != "PASS":
		return provider.ProofNoReport
	}
	return provider.ProofReported
}
