// Package monitor는 주기적으로 저장소를 조회해 현재 상태를 보관하고 알림을 보낸다.
// 데이터 출처(Source)를 모르기 때문에 개인용 모드와 데모 모드가 같은 코드를 쓴다.
package monitor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/alert"
	"github.com/songyu0608/gh-ci-monitor/internal/model"
	"github.com/songyu0608/gh-ci-monitor/internal/notify"
	"github.com/songyu0608/gh-ci-monitor/internal/report"
)

const (
	workers       = 4
	maxEvents     = 100
	refreshGap    = 10 * time.Second
	pendingMaxAge = 24 * time.Hour
)

// Source는 저장소 데이터의 출처다.
type Source interface {
	Fetch(ctx context.Context, ref model.RepoRef) (model.RepoData, error)
	RateLimit() *model.RateLimit
}

type Options struct {
	Refs                []model.RepoRef
	Source              Source
	Interval            time.Duration
	Window              int
	Notifiers           []notify.Notifier
	NotifyRecovery      bool
	NotifyDeployFailure bool
	PrivateDetails      bool   // Private 저장소 알림에 이름과 내용을 포함한다
	StatePath           string // 비어 있으면 파일에 저장하지 않는다
	Demo                bool
	Now                 func() time.Time
	Logger              *slog.Logger
}

func (o Options) notifyEnabled(kind model.EventKind) bool {
	switch kind {
	case model.EventCIRecovery:
		return o.NotifyRecovery
	case model.EventDeployFailure:
		return o.NotifyDeployFailure
	default:
		return true
	}
}

type Monitor struct {
	opt               Options
	trigger           chan struct{}
	pollMu            sync.Mutex // 조회가 겹치지 않게 한다
	savePrunedPending bool

	mu         sync.RWMutex
	st         persisted
	paused     time.Time
	lastPoll   time.Time
	notifyErrs map[string]model.Message // 채널 → 마지막 오류
}

func New(opt Options) (*Monitor, error) {
	st, corrupt, err := loadState(opt.StatePath, opt.Now())
	if err != nil {
		return nil, fmt.Errorf("상태 파일을 읽을 수 없습니다: %w", err)
	}
	if corrupt {
		opt.Logger.Warn("상태 파일을 해석할 수 없어 새로 시작합니다", "보관", opt.StatePath+".corrupt")
	}
	m := &Monitor{opt: opt, trigger: make(chan struct{}, 1), st: st, notifyErrs: map[string]model.Message{}}
	m.prune()
	m.savePrunedPending = len(m.st.Pending) != len(st.Pending)
	return m, nil
}

// prune은 등록이 해제된 저장소의 정보를 지우고, 새로 등록된 저장소의 자리를 만든다.
func (m *Monitor) prune() {
	keep := map[string]bool{}
	for _, ref := range m.opt.Refs {
		key := ref.Key()
		keep[key] = true
		r, ok := m.st.Repos[key]
		if !ok {
			r = emptyStatus(ref)
		}
		r.Stale = !r.FetchedAt.IsZero()
		m.st.Repos[key] = r
	}
	for key := range m.st.Repos {
		if !keep[key] {
			delete(m.st.Repos, key)
		}
	}
	for key := range m.st.Alerts {
		if !keep[key] {
			delete(m.st.Alerts, key)
		}
	}
	m.st.Events = slices.DeleteFunc(m.st.Events, func(e model.Event) bool { return !keep[e.RepoKey] })
	// 재시작 전에 끈 알림은 대기 목록에서만 빼고 화면 기록은 남긴다.
	m.st.Pending = slices.DeleteFunc(m.st.Pending, func(d delivery) bool {
		return !keep[d.Event.RepoKey] || !m.opt.notifyEnabled(d.Event.Kind)
	})
}

func emptyStatus(ref model.RepoRef) model.RepoStatus {
	return model.RepoStatus{
		Key: ref.Key(), Owner: ref.Owner, Name: ref.Name, Branch: ref.Branch, Health: model.HealthUnknown,
		Workflows: []model.WorkflowStatus{}, Runs: []model.Run{}, Deployments: []model.Deployment{},
	}
}

// Run은 ctx가 끝날 때까지 주기적으로 조회한다.
func (m *Monitor) Run(ctx context.Context) {
	t := time.NewTicker(m.opt.Interval)
	defer t.Stop()
	for {
		m.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.trigger:
		}
	}
}

// Refresh는 즉시 조회를 예약한다. 방금 조회했거나 한도 때문에 멈춘 상태면 false를 돌려준다.
func (m *Monitor) Refresh() bool {
	m.mu.RLock()
	now := m.opt.Now()
	tooSoon := now.Sub(m.lastPoll) < refreshGap || now.Before(m.paused)
	m.mu.RUnlock()
	if tooSoon {
		return false
	}
	select {
	case m.trigger <- struct{}{}:
	default: // 이미 예약됨
	}
	return true
}

type result struct {
	data model.RepoData
	err  error
}

// Poll은 모든 저장소를 한 번 조회하고, 상태를 저장한 뒤 알림을 보낸다.
func (m *Monitor) Poll(ctx context.Context) {
	m.pollMu.Lock()
	defer m.pollMu.Unlock()

	// 첫 조회 중 서버가 종료돼도 다음 시작 때 취소한 알림이 되살아나지 않게 한다.
	if m.savePrunedPending {
		m.save()
		m.savePrunedPending = false
	}

	now := m.opt.Now()
	m.mu.RLock()
	paused := now.Before(m.paused)
	m.mu.RUnlock()
	var confirmed map[string]model.RepoIdentity // 조회를 건너뛴 주기에는 공개로 확인된 저장소가 없다
	if !paused {
		results := m.fetchAll(ctx)
		if ctx.Err() != nil {
			return // 종료 중에 끊긴 조회를 오류로 기록하지 않는다
		}
		confirmed = m.confirmedPublic(results)
		m.apply(results, now, confirmed)
		m.save() // 전송 도중 종료되어도 알림을 잃지 않도록 먼저 저장한다
	}
	if m.deliver(ctx, now, confirmed) {
		m.save()
	}
}

func (m *Monitor) fetchAll(ctx context.Context) []result {
	results := make([]result, len(m.opt.Refs))
	var limited sync.Map // 한 요청이 한도에 걸리면 나머지는 요청하지 않는다
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i, ref := range m.opt.Refs {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			if e, ok := limited.Load("err"); ok {
				results[i].err = e.(error)
				return
			}
			d, err := m.opt.Source.Fetch(ctx, ref)
			if rl, ok := errors.AsType[*model.RateLimitError](err); ok {
				limited.Store("err", rl)
			}
			results[i] = result{d, err}
		})
	}
	wg.Wait()
	return results
}

func (m *Monitor) apply(results []result, now time.Time, confirmed map[string]model.RepoIdentity) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastPoll = now
	m.paused = time.Time{}
	for i, res := range results {
		key := m.opt.Refs[i].Key()
		if res.err != nil {
			if rl, ok := errors.AsType[*model.RateLimitError](res.err); ok && rl.Until.After(m.paused) {
				m.paused = rl.Until
			}
			r := m.st.Repos[key]
			r.Error, r.Stale = model.MessageOf(res.err), !r.FetchedAt.IsZero()
			r.Visibility = r.Visibility.AfterFailure()
			if !r.Stale {
				r.Health = model.HealthError
			}
			m.st.Repos[key] = r
			m.opt.Logger.Warn("저장소 조회 실패", "대상", key, "원인", res.err)
			continue
		}
		next, events := alert.Detect(m.st.Alerts[key], res.data, now)
		m.st.Alerts[key] = next
		status := report.Build(res.data, m.opt.Window, now)
		publicRepo, ok := confirmed[strings.ToLower(m.opt.Refs[i].FullName())]
		if !ok && !m.opt.Demo && !res.data.Private {
			status.Visibility = model.VisibilityUnknown
		}
		m.st.Repos[key] = status
		for _, e := range events {
			m.st.Events = append(m.st.Events, e)
			m.opt.Logger.Info("이벤트 감지", "종류", e.Kind, "대상", e.RepoKey)
			if !m.opt.notifyEnabled(e.Kind) {
				continue
			}
			for _, n := range m.opt.Notifiers {
				m.st.Pending = append(m.st.Pending, delivery{
					Channel: n.Name(), Event: e,
					PublicRepoAtDetection:     publicRepo,
					PrivateDetailsAtDetection: m.opt.PrivateDetails,
				})
			}
		}
	}
	slices.SortStableFunc(m.st.Events, func(a, b model.Event) int { return a.OccurredAt.Compare(b.OccurredAt) })
	if extra := len(m.st.Events) - maxEvents; extra > 0 {
		m.st.Events = slices.Delete(m.st.Events, 0, extra)
	}
}

// deliver는 감지 때와 전송 때 모두 공개로 확인됐거나, 두 시점 모두 상세 전송을 허용한 경우에만 상세를 보낸다.
// 실패한 알림은 다음 조회 때 다시 시도하고 24시간이 지나면 버린다.
// 대기 목록이 바뀌었으면 true를 돌려준다.
func (m *Monitor) deliver(ctx context.Context, now time.Time, confirmed map[string]model.RepoIdentity) bool {
	m.mu.RLock()
	pending := slices.Clone(m.st.Pending)
	m.mu.RUnlock()
	if len(pending) == 0 {
		return false
	}
	byName := map[string]notify.Notifier{}
	for _, n := range m.opt.Notifiers {
		byName[n.Name()] = n
	}
	errs := map[string]model.Message{}
	left := []delivery{}
	for _, d := range pending {
		n, ok := byName[d.Channel]
		if !ok || now.Sub(d.Event.OccurredAt) > pendingMaxAge {
			continue
		}
		if !errs[d.Channel].IsZero() { // 이미 실패한 채널에 연달아 요청하지 않는다
			left = append(left, d)
			continue
		}
		e := d.Event
		repo, confirmedNow := confirmed[strings.ToLower(e.Repo)]
		public := confirmedNow && !e.Private && repo == d.PublicRepoAtDetection
		allowPrivate := d.PrivateDetailsAtDetection && m.opt.PrivateDetails
		if !public && !allowPrivate {
			e = notify.Redact(e)
		}
		if err := n.Send(ctx, e); err != nil {
			errs[d.Channel] = model.MessageOf(err)
			left = append(left, d)
			m.opt.Logger.Warn("알림 전송 실패, 다음 조회 때 재시도", "채널", d.Channel, "원인", err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st.Pending, m.notifyErrs = left, errs
	return len(left) != len(pending)
}

// confirmedPublic은 이번 조회에서 모든 브랜치와 이전 이름까지 공개로 확인된 저장소만 돌려준다.
// 이름 하나에 ID가 여럿이거나, ID 하나에 정규 이름이 여럿이면 관련된 판정을 모두 보류한다.
func (m *Monitor) confirmedPublic(results []result) map[string]model.RepoIdentity {
	byName := map[string]model.RepoIdentity{}
	byID := map[int64]string{}
	denied := map[int64]bool{}
	for i, res := range results {
		repo := res.data.Identity
		if _, ok := model.ParseRepoName(repo.FullName); repo.ID <= 0 || !ok {
			// 404 등으로 식별자가 없으면 어느 저장소의 옛 이름인지 알 수 없다.
			return nil
		}
		repo.FullName = strings.ToLower(repo.FullName)
		if res.err != nil || res.data.Private {
			denied[repo.ID] = true
		}
		if prev, ok := byID[repo.ID]; ok && prev != repo.FullName {
			denied[repo.ID] = true
		}
		byID[repo.ID] = repo.FullName
		for _, name := range []string{strings.ToLower(m.opt.Refs[i].FullName()), repo.FullName} {
			if prev, ok := byName[name]; ok && prev.ID != repo.ID {
				denied[prev.ID], denied[repo.ID] = true, true
			}
			byName[name] = repo
		}
	}
	for name, repo := range byName {
		if denied[repo.ID] {
			delete(byName, name)
		}
	}
	return byName
}

func (m *Monitor) save() {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if err := saveState(m.opt.StatePath, m.st); err != nil {
		m.opt.Logger.Error("상태 파일 저장 실패", "원인", err)
	}
}

// Snapshot은 화면과 CLI가 쓰는 현재 상태의 사본이다. 저장소는 등록 순서대로 담는다.
func (m *Monitor) Snapshot() model.Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.opt.Now()
	s := model.Snapshot{
		Demo: m.opt.Demo, GeneratedAt: now, PollIntervalSec: int(m.opt.Interval / time.Second),
		RateLimit: m.opt.Source.RateLimit(), Repos: []model.RepoStatus{}, Events: []model.Event{},
	}
	if now.Before(m.paused) {
		s.PausedUntil = m.paused
	}
	for _, ref := range m.opt.Refs {
		s.Repos = append(s.Repos, m.st.Repos[ref.Key()])
	}
	for _, e := range slices.Backward(m.st.Events) {
		s.Events = append(s.Events, e)
	}
	for _, n := range m.opt.Notifiers {
		if msg := m.notifyErrs[n.Name()]; !msg.IsZero() {
			s.NotifyErrors = append(s.NotifyErrors, model.NotifyError{Channel: n.Name(), Message: msg})
		}
	}
	return s
}
