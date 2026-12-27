// Package model은 모든 계층이 공유하는 도메인 타입을 정의한다.
// 데이터가 GitHub에서 왔는지 데모에서 왔는지는 이 타입만으로 구분하지 않는다.
package model

import (
	"regexp"
	"strings"
	"time"
)

// Health는 저장소나 워크플로의 최종 판정이다.
type Health string

const (
	HealthPassing Health = "passing"
	HealthFailing Health = "failing"
	HealthUnknown Health = "unknown" // 판정할 완료 실행이 없음
	// HealthUnconfirmed는 판정에 필요한 실행을 다 확인하지 못했다는 뜻이다. 정상으로 취급하지 않는다.
	HealthUnconfirmed Health = "unconfirmed"
	HealthError       Health = "error" // 조회 자체가 실패했고 이전 데이터도 없음
)

// Visibility는 저장소의 공개 여부다. 확인하지 못한 상태를 공개와 구분하기 위해 bool 대신 세 값을 쓴다.
// 빈 값이 "모름"이므로 초기화나 이관에서 값이 빠져도 공개로 읽히지 않는다.
type Visibility string

const (
	VisibilityUnknown Visibility = "" // 공개로 취급하지 않는다
	VisibilityPublic  Visibility = "public"
	VisibilityPrivate Visibility = "private"
)

// VisibilityOf는 성공한 조회 결과를 바꾼다.
func VisibilityOf(private bool) Visibility {
	if private {
		return VisibilityPrivate
	}
	return VisibilityPublic
}

// AfterFailure는 조회에 실패했을 때의 공개 여부다. 비공개는 유지하고 공개는 취소한다.
// 공개 저장소를 갑자기 조회할 수 없게 되었다면 비공개로 바뀌었을 수 있기 때문이다.
func (v Visibility) AfterFailure() Visibility {
	if v == VisibilityPublic {
		return VisibilityUnknown
	}
	return v
}

// Outcome은 실행 하나를 집계 관점에서 분류한 값이다.
type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	OutcomeFailure Outcome = "failure"
	OutcomeActive  Outcome = "active"  // 아직 끝나지 않음
	OutcomeNeutral Outcome = "neutral" // 취소, 건너뜀 등 성패 집계에서 제외
)

// RepoRef는 모니터링 대상 하나를 가리킨다. Branch가 비어 있으면 기본 브랜치다.
type RepoRef struct {
	Owner  string `json:"owner"`
	Name   string `json:"name"`
	Branch string `json:"branch,omitempty"`
}

var repoName = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_-]*)/([A-Za-z0-9._-]+)$`)

// ParseRepoName은 설정과 GitHub 응답의 소유자/저장소 이름을 같은 기준으로 확인한다.
func ParseRepoName(name string) (RepoRef, bool) {
	m := repoName.FindStringSubmatch(name)
	if m == nil || m[2] == "." || m[2] == ".." {
		return RepoRef{}, false
	}
	return RepoRef{Owner: m[1], Name: m[2]}, true
}

func (r RepoRef) FullName() string { return r.Owner + "/" + r.Name }

// Key는 상태 저장과 UI에서 쓰는 고유 식별자다.
// GitHub 저장소 이름은 대소문자를 구분하지 않으므로 소문자로 맞춘다. 브랜치는 구분한다.
func (r RepoRef) Key() string {
	k := strings.ToLower(r.FullName())
	if r.Branch != "" {
		k += "@" + r.Branch
	}
	return k
}

type Step struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

// Job은 실패한 Job만 담는다.
type Job struct {
	Name        string `json:"name"`
	Conclusion  string `json:"conclusion"`
	URL         string `json:"url,omitempty"`
	DurationSec int64  `json:"duration_sec"`
	FailedSteps []Step `json:"failed_steps"`
}

type Run struct {
	ID          int64     `json:"id"`
	Number      int       `json:"number"`
	Attempt     int       `json:"attempt"`
	WorkflowID  int64     `json:"workflow_id"`
	Workflow    string    `json:"workflow"`
	Title       string    `json:"title"`
	Branch      string    `json:"branch"`
	SHA         string    `json:"sha"`
	Event       string    `json:"event"`
	Actor       string    `json:"actor"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	URL         string    `json:"url,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at,omitzero"`
	// JobsLoaded가 false이면 실패 Job을 아직 조회하지 않았거나 조회에 실패한 것이다.
	JobsLoaded bool `json:"jobs_loaded"`
	// JobsTruncated가 true이면 Job이 너무 많아 일부만 조회한 것이다.
	JobsTruncated bool  `json:"jobs_truncated,omitempty"`
	FailedJobs    []Job `json:"failed_jobs,omitempty"`
}

// Outcome은 GitHub의 status/conclusion 조합을 집계용 분류로 바꾼다.
func (r Run) Outcome() Outcome {
	if r.Status != "completed" {
		return OutcomeActive
	}
	switch r.Conclusion {
	case "success":
		return OutcomeSuccess
	case "failure", "timed_out", "startup_failure":
		return OutcomeFailure
	default:
		return OutcomeNeutral
	}
}

// Conclusive는 성공률과 상태 판정에 쓸 수 있는 실행인지 알려 준다.
func (r Run) Conclusive() bool {
	o := r.Outcome()
	return o == OutcomeSuccess || o == OutcomeFailure
}

// Duration은 완료된 실행의 소요 시간이다. 진행 중이면 0이다.
func (r Run) Duration() time.Duration {
	if r.CompletedAt.IsZero() || r.StartedAt.IsZero() || r.CompletedAt.Before(r.StartedAt) {
		return 0
	}
	return r.CompletedAt.Sub(r.StartedAt)
}

// DeployRule은 GitHub 배포 기록을 남기지 않는 프로젝트에서 배포로 볼 Actions 실행을 지정한다.
type DeployRule struct {
	Name     string // 화면에 표시할 환경 이름
	Workflow string // 워크플로 이름 또는 파일 이름
	Job      string // 비어 있으면 워크플로 전체 결과를 쓴다
	Step     string // 비어 있으면 Job 전체 결과를 쓴다
	AnyRef   bool   // 모니터링 브랜치 외의 브랜치와 태그 실행도 본다
}

// 배포 상태를 확인한 방법
const (
	DeployFromGitHub  = "github"  // GitHub 배포 기록
	DeployFromActions = "actions" // DeployRule로 지정한 Actions 실행
)

// Deployment의 State는 GitHub 배포 상태 값에 skipped, cancelled, unconfirmed를 더한 것이다.
type Deployment struct {
	ID          string    `json:"id"`
	Source      string    `json:"source"`
	Detail      Message   `json:"detail,omitzero"` // 확인하지 못한 이유 등
	Environment string    `json:"environment"`
	State       string    `json:"state"`
	Ref         string    `json:"ref"`
	SHA         string    `json:"sha"`
	Creator     string    `json:"creator"`
	URL         string    `json:"url,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (d Deployment) Failed() bool { return d.State == "failure" || d.State == "error" }

// WorkflowRef는 워크플로 하나를 가리킨다.
type WorkflowRef struct {
	ID   int64
	Name string // 워크플로 목록 자체를 조회하지 못했으면 비어 있다
}

// RepoIdentity는 설정한 이름과 별개로 GitHub가 확인한 저장소의 ID와 정규 이름이다.
type RepoIdentity struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

// RepoData는 Source가 저장소 하나에 대해 돌려주는 원본 데이터다. Runs는 최신순이다.
type RepoData struct {
	Ref              RepoRef
	Identity         RepoIdentity
	Private          bool
	Branch           string // 실제로 조회한 브랜치
	URL              string
	Runs             []Run
	Unconfirmed      []WorkflowRef // 활성이지만 최신 결과를 확인하지 못한 워크플로
	Deployments      []Deployment  // 환경별 최신 1건
	DeploymentsError Message       // 비어 있지 않으면 GitHub 배포 기록 조회 실패
}

type RateLimit struct {
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	Reset     time.Time `json:"reset"`
}

// Stats는 최근 실행 집계다. SuccessRate는 집계할 실행이 없으면 nil이다.
// MedianDurationSec은 성공한 실행의 중앙값이며, 저장소 단위에서는 가장 오래 걸리는 워크플로의 값이다.
type Stats struct {
	Conclusive        int      `json:"conclusive"`
	Succeeded         int      `json:"succeeded"`
	SuccessRate       *float64 `json:"success_rate"`
	MedianDurationSec *int64   `json:"median_duration_sec"`
}

type WorkflowStatus struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Health  Health `json:"health"`
	Running bool   `json:"running"`
	Latest  *Run   `json:"latest,omitempty"` // 판정 근거가 된 최신 실행
	Stats
}

type RepoStatus struct {
	Key              string           `json:"key"`
	Owner            string           `json:"owner"`
	Name             string           `json:"name"`
	Branch           string           `json:"branch"`
	Visibility       Visibility       `json:"visibility"`
	URL              string           `json:"url,omitempty"`
	Health           Health           `json:"health"`
	Running          bool             `json:"running"`
	Error            Message          `json:"error,omitzero"`
	Stale            bool             `json:"stale"` // 마지막 조회 실패로 이전 데이터를 보여 주는 중
	FetchedAt        time.Time        `json:"fetched_at,omitzero"`
	Workflows        []WorkflowStatus `json:"workflows"`
	Runs             []Run            `json:"runs"`
	Deployments      []Deployment     `json:"deployments"`
	DeploymentsError Message          `json:"deployments_error,omitzero"`
	Stats
}

type EventKind string

const (
	EventCIFailure     EventKind = "ci_failure"
	EventCIRecovery    EventKind = "ci_recovery"
	EventDeployFailure EventKind = "deploy_failure"
)

// Event는 알림 1건이다.
type Event struct {
	ID          string    `json:"id"`
	Kind        EventKind `json:"kind"`
	RepoKey     string    `json:"repo_key"`
	Repo        string    `json:"repo"`
	Private     bool      `json:"private"`
	Workflow    string    `json:"workflow,omitempty"`
	RunNumber   int       `json:"run_number,omitempty"`
	Attempt     int       `json:"attempt,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Branch      string    `json:"branch,omitempty"`
	SHA         string    `json:"sha,omitempty"`
	Title       string    `json:"title,omitempty"`
	Actor       string    `json:"actor,omitempty"`
	URL         string    `json:"url,omitempty"`
	FailedJobs  []Job     `json:"failed_jobs,omitempty"`
	Truncated   bool      `json:"jobs_truncated,omitempty"`
	OccurredAt  time.Time `json:"occurred_at"`
}

type Snapshot struct {
	Demo            bool          `json:"demo"`
	Static          bool          `json:"static"` // 정적 데모 사이트. 시각은 GeneratedAt 기준으로 표시한다
	GeneratedAt     time.Time     `json:"generated_at"`
	PollIntervalSec int           `json:"poll_interval_sec"`
	PausedUntil     time.Time     `json:"paused_until,omitzero"`
	RateLimit       *RateLimit    `json:"rate_limit,omitempty"`
	Repos           []RepoStatus  `json:"repos"`
	Events          []Event       `json:"events"` // 최신순
	NotifyErrors    []NotifyError `json:"notify_errors,omitempty"`
}

// RateLimitError는 Until까지 모든 요청을 멈춰야 한다는 뜻이다.
type RateLimitError struct{ Until time.Time }

func (e *RateLimitError) Message() Message { return Message{Code: MsgRateLimited} }
func (e *RateLimitError) Error() string    { return e.Message().String() }
