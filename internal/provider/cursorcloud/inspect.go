package cursorcloud

import (
	"context"
	"path"
	"strings"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/web"
)

// AgentURL deliberately ignores remote URL fields and accepts only canonical IDs.
func AgentURL(id string) string {
	if !agentID(id) {
		return ""
	}
	return "https://cursor.com/agents/" + id
}

// InspectCloud performs at most three reads. Never download artifacts or
// propagate the potentially sensitive prompt, run result, paths or signed URLs.
func (a *Adapter) InspectCloud(ctx context.Context, key, id string) (provider.CloudReport, error) {
	return a.InspectProof(ctx, key, id, nil)
}

// InspectProof also judges the evidence one launch was asked to leave. The
// reply and the file names are compared here and never leave this package.
func (a *Adapter) InspectProof(ctx context.Context, key, id string, proof *Proof) (provider.CloudReport, error) {
	var empty provider.CloudReport
	agent, err := a.agent(ctx, key, id)
	if err != nil {
		return empty, err
	}
	out := provider.CloudReport{AgentID: id, AgentStatus: field(agent, "status"), RunID: field(agent, "latestRunId")}
	switch out.AgentStatus {
	case "ACTIVE", "IDLE", "ARCHIVED":
	default:
		return empty, badResponse()
	}
	result := ""
	if out.RunID != "" {
		if !runID(out.RunID) {
			return empty, badResponse()
		}
		run, err := a.run(ctx, key, id, out.RunID)
		if err != nil {
			return empty, err
		}
		out.RunStatus = field(run, "status")
		switch out.RunStatus {
		case "CREATING", "RUNNING", "WAITING_FOR_BACKGROUND_WORK", "FINISHED", "ERROR", "CANCELLED", "EXPIRED":
		default:
			return empty, badResponse()
		}
		result = field(run, "result")
		for _, b := range web.Records(web.Record(run["git"])["branches"]) {
			out.PullRequest = out.PullRequest || field(b, "prUrl") != ""
		}
		out.RunStartMs = timestamp(field(run, "createdAt"))
		out.RunUpdateMs = timestamp(field(run, "updatedAt"))
	}
	m, err := a.read(ctx, key, "/v1/agents/"+id+"/artifacts")
	if err == nil {
		out.Artifacts = mediaSummary(m, out.RunStartMs)
	}
	if proof != nil {
		out.Proof = judgeProof(out, *proof, result, m)
	}
	return out, nil
}

func mediaKind(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".heic":
		return "image"
	case ".mp4", ".mov", ".webm", ".m4v":
		return "video"
	}
	return ""
}

func mediaSummary(m map[string]any, start int64) *provider.CloudArtifacts {
	items, ok := m["items"].([]any)
	if !ok || field(m, "nextCursor") != "" {
		return nil
	}
	var out provider.CloudArtifacts
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			return nil
		}
		name, ok := item["path"].(string)
		size, valid := web.Integer(item["sizeBytes"])
		at := timestamp(field(item, "updatedAt"))
		if !ok || name == "" || !valid || size < 0 || at <= 0 {
			return nil
		}
		if size == 0 {
			continue
		}
		switch mediaKind(name) {
		case "image":
			out.Images++
		case "video":
			out.Videos++
		default:
			continue
		}
		out.LatestMediaMs = max(out.LatestMediaMs, at)
		if at < start {
			out.OlderMedia++
		}
	}
	return &out
}
