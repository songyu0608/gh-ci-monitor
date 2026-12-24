package github

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

const (
	stateSkipped     = "skipped"
	stateCancelled   = "cancelled"
	stateUnconfirmed = "unconfirmed"
)

// checkDeploy는 규칙이 가리키는 최신 실행에서 배포 결과를 읽는다.
// 실행 전체가 성공해도 배포 단계는 건너뛰었을 수 있으므로 지정한 Job과 단계의 결과만 믿는다.
// 근거를 찾지 못하면 성공으로 추정하지 않고 이유와 함께 unconfirmed로 표시한다.
func (c *Client) checkDeploy(ctx context.Context, src runSource, rule model.DeployRule, active []workflow, known bool, data model.RepoData, jobs *jobStore) (model.Deployment, error) {
	d := model.Deployment{ID: "actions:" + rule.Name, Source: model.DeployFromActions, Environment: rule.Name, State: stateUnconfirmed}
	unconfirmed := func(code, arg string) (model.Deployment, error) {
		d.State, d.Detail = stateUnconfirmed, model.Message{Code: code, Arg: arg}
		return d, nil
	}
	if !known {
		return unconfirmed(model.MsgWorkflowList, "")
	}
	i := slices.IndexFunc(active, func(w workflow) bool {
		return strings.EqualFold(w.Name, rule.Workflow) || path.Base(w.Path) == rule.Workflow
	})
	if i < 0 {
		return unconfirmed(model.MsgWorkflowMissing, rule.Workflow)
	}
	runs := data.Runs
	if rule.AnyRef {
		list, err := c.listRuns(ctx, src, fmt.Sprintf("/actions/workflows/%d/runs", active[i].ID), "", workflowRuns)
		if err != nil {
			if fatal(ctx, err) {
				return d, err
			}
			return unconfirmed(model.MsgRunsFailed, "")
		}
		runs = list.runs
	}
	i = slices.IndexFunc(runs, func(r model.Run) bool { return r.WorkflowID == active[i].ID })
	if i < 0 {
		return unconfirmed(model.MsgRunsMissing, "")
	}

	r := runs[i]
	d.ID = fmt.Sprintf("actions:%s:%s", rule.Name, jobKey(r))
	d.Ref, d.SHA, d.Creator, d.URL, d.CreatedAt, d.UpdatedAt = r.Branch, r.SHA, r.Actor, r.URL, r.CreatedAt, r.StartedAt
	if r.Outcome() == model.OutcomeActive {
		if d.State = "queued"; r.Status == "in_progress" {
			d.State = "in_progress"
		}
		return d, nil
	}
	d.UpdatedAt = r.CompletedAt
	if rule.Job == "" {
		d.State = deployState(r.Conclusion)
		return d, nil
	}
	list, err := jobs.get(ctx, r)
	if err != nil {
		if fatal(ctx, err) {
			return d, err
		}
		return unconfirmed(model.MsgJobsFailed, "")
	}
	states := []string{}
	for _, j := range list.jobs {
		// 매트릭스 Job은 "이름 (값)" 형태로 나뉘어 나온다.
		if j.Name != rule.Job && !strings.HasPrefix(j.Name, rule.Job+" (") {
			continue
		}
		if u := safeURL(j.URL); u != "" {
			d.URL = u
		}
		states = append(states, jobState(j, rule.Step))
	}
	d.State = worst(states)
	switch {
	case d.State == "failure": // 일부만 봤더라도 실패는 확정이다
	case list.truncated: // 뒷부분에 같은 매트릭스의 다른 Job이 있을 수 있다
		return unconfirmed(model.MsgJobsPartial, "")
	case len(states) == 0:
		return unconfirmed(model.MsgJobMissing, rule.Job)
	case d.State == stateUnconfirmed:
		return unconfirmed(model.MsgResultUnknown, "")
	}
	return d, nil
}

func jobState(j apiJob, step string) string {
	if step == "" || j.Conclusion == "skipped" {
		return deployState(j.Conclusion)
	}
	states := []string{}
	for _, s := range j.Steps {
		if s.Name == step {
			states = append(states, deployState(s.Conclusion))
		}
	}
	if len(states) == 0 {
		return stateUnconfirmed
	}
	return worst(states)
}

func deployState(conclusion string) string {
	switch conclusion {
	case "success", stateSkipped, stateCancelled:
		return conclusion
	case "failure", "timed_out", "startup_failure":
		return "failure"
	default:
		return stateUnconfirmed
	}
}

// worst는 여러 결과 중 가장 주의가 필요한 것을 고른다. 전부 성공해야 성공이다.
func worst(states []string) string {
	for _, s := range []string{"failure", stateUnconfirmed, stateCancelled, stateSkipped} {
		if slices.Contains(states, s) {
			return s
		}
	}
	return "success"
}
