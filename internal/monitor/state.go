package monitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/alert"
	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

// stateVersion을 올릴 때는 migrate에 이전 형식의 변환을 추가하고 testdata에 실제 파일을 남긴다.
const stateVersion = 6

var errNewerState = errors.New("더 새로운 버전의 gh-ci-monitor가 만든 상태 파일입니다. 프로그램을 업데이트하세요")

// persisted는 재시작 후에도 유지할 내용이다. Private 저장소 이름과 커밋 제목이 들어 있으므로
// 저장소 밖에 0600 권한으로 저장한다.
type persisted struct {
	Version int                         `json:"version"`
	Alerts  map[string]alert.State      `json:"alerts"`
	Repos   map[string]model.RepoStatus `json:"repos"`
	Events  []model.Event               `json:"events"`
	Pending []delivery                  `json:"pending,omitempty"`
}

// delivery는 아직 전송하지 못한 알림이다. 채널마다 따로 기록해 한 채널의 장애가 중복 전송으로 이어지지 않게 한다.
type delivery struct {
	Channel string      `json:"channel"`
	Event   model.Event `json:"event"`
	// Event.Private은 한 브랜치의 결과다. 재시도해도 감지 당시의 전체 판정과 설정은 바꾸지 않는다.
	PublicRepoAtDetection     model.RepoIdentity `json:"public_repo_at_detection,omitzero"`
	PrivateDetailsAtDetection bool               `json:"private_details_at_detection"`
}

// loadState는 상태 파일을 읽고 이전 형식이면 변환한다.
// 해석할 수 없는 파일은 옆에 보관하고 corrupt=true를 돌려준다. 이때 모든 저장소의 공개 여부는 "모름"이 된다.
func loadState(path string, now time.Time) (st persisted, corrupt bool, err error) {
	empty := persisted{Version: stateVersion, Alerts: map[string]alert.State{}, Repos: map[string]model.RepoStatus{}}
	if path == "" {
		return empty, false, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, false, nil
	}
	if err != nil {
		return empty, false, err
	}
	st, err = migrate(b, now)
	if errors.Is(err, errNewerState) {
		return empty, false, err
	}
	if err != nil {
		return empty, true, os.Rename(path, path+".corrupt")
	}
	return st, false, nil
}

// saveState는 임시 파일에 쓴 뒤 이름을 바꿔, 중간에 종료되어도 기존 파일이 깨지지 않게 한다.
func saveState(path string, st persisted) error {
	if path == "" {
		return nil
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-*") // CreateTemp는 0600으로 만든다
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(b)
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ConfirmedPublic은 마지막 조회에서 공개로 확인된 저장소를 돌려준다. guard 명령이 사용한다.
// 같은 저장소의 등록 건이 여러 개면 모두 공개로 확인되어야 한다. visibility가 없는 이전 형식은 근거로 쓰지 않는다.
func ConfirmedPublic(path string) (map[string]bool, error) {
	out := map[string]bool{}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var st struct {
		Repos map[string]struct {
			Owner      string           `json:"owner"`
			Name       string           `json:"name"`
			Visibility model.Visibility `json:"visibility"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("상태 파일을 해석할 수 없습니다: %w", err)
	}
	for _, r := range st.Repos {
		full := model.RepoRef{Owner: r.Owner, Name: r.Name}.Key()
		before, seen := out[full]
		out[full] = r.Visibility == model.VisibilityPublic && (before || !seen)
	}
	maps.DeleteFunc(out, func(_ string, public bool) bool { return !public })
	return out, nil
}
