package cursorcloud

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"time"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/web"
)

const (
	CodeEnvironment = "CURSOR_ENVIRONMENT_AMBIGUOUS_OR_MISSING"
	CodePlatform    = "CURSOR_PLATFORM_UNVERIFIED"
	CodeBuild       = "CURSOR_BUILD_NOT_READY"
)

var buildID = regexp.MustCompile("(?i)^bld-[0-9]{8}-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

// The query is a case-insensitive substring search. Only an exhaustive walk
// with one exact hit can be used for the name-only agent creation API.
func (a *Adapter) environmentID(ctx context.Context, key, name string) (string, error) {
	q := url.Values{"query": {name}, "named": {"true"}, "limit": {"100"}}
	seen := map[string]bool{}
	id := ""
	for page := 0; page < maxAgentPages; page++ {
		m, err := a.read(ctx, key, "/v1/environments?"+q.Encode())
		if err != nil {
			return "", err
		}
		rows, ok := m["items"].([]any)
		if !ok {
			return "", badResponse()
		}
		for _, row := range rows {
			item := web.Record(row)
			if field(item, "name") == "" {
				return "", badResponse()
			}
			if field(item, "name") != name {
				continue
			}
			if id != "" {
				return "", &provider.Error{Code: CodeEnvironment}
			}
			id = field(item, "id")
			if !typedID(id, "") {
				return "", badResponse()
			}
		}
		cursor, more := m["nextCursor"]
		if !more {
			if id == "" {
				return "", &provider.Error{Code: CodeEnvironment}
			}
			return id, nil
		}
		next, ok := cursor.(string)
		if !ok || next == "" || len(next) > 1024 || seen[next] {
			return "", badResponse()
		}
		seen[next] = true
		q.Set("cursor", next)
	}
	return "", &provider.Error{Code: CodeEnvironment}
}

// CheckStart reads metadata only. Never expose setup scripts, build logs or
// secrets. A repoFile can override the saved JSON at launch, so this check
// cannot establish the platform for a file-backed environment.
func (a *Adapter) CheckStart(ctx context.Context, key string) (provider.StartTarget, error) {
	var empty provider.StartTarget
	selected := a.environment.Load()
	name := selected.name
	if PlatformLabel(selected.platform) == "" {
		return empty, &provider.Error{Code: CodePlatform}
	}
	if name == "" {
		return empty, &provider.Error{Code: provider.CodeUnavailable}
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	id, err := a.environmentID(ctx, key, name)
	if err != nil {
		return empty, err
	}
	path := "/v1/environments/" + id
	detail, err := a.read(ctx, key, path)
	if err != nil {
		return empty, err
	}
	if field(detail, "id") != id || field(detail, "name") != name {
		return empty, &provider.Error{Code: CodeEnvironment}
	}
	var config map[string]any
	_, file := detail["repoFile"]
	if file || json.Unmarshal([]byte(field(detail, "environmentJson")), &config) != nil || config["platform"] != selected.platform {
		return empty, &provider.Error{Code: CodePlatform}
	}
	builds, err := a.read(ctx, key, path+"/builds?limit=1")
	if err != nil {
		return empty, err
	}
	rows, ok := builds["items"].([]any)
	if !ok || len(rows) != 1 {
		return empty, &provider.Error{Code: CodeBuild}
	}
	latest := web.Record(rows[0])
	if state, reported := latest["snapshotState"]; reported && state != "ACTIVE" {
		return empty, &provider.Error{Code: CodeBuild}
	}
	bid := field(latest, "id")
	if !buildID.MatchString(bid) || field(latest, "environmentId") != id || latest["draft"] != false || field(latest, "status") != "SUCCEEDED" {
		return empty, &provider.Error{Code: CodeBuild}
	}
	active, err := a.read(ctx, key, path+"/builds/active")
	if err != nil {
		return empty, err
	}
	if field(active, "type") != "build" || field(active, "buildId") != bid {
		return empty, &provider.Error{Code: CodeBuild}
	}
	if selected != a.environment.Load() {
		return empty, &provider.Error{Code: CodeEnvironment}
	}
	return provider.StartTarget{Name: name, Platform: selected.platform, EnvironmentID: id, BuildID: bid}, nil
}
