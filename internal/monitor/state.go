package monitor

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/songyu0608/gh-ci-monitor/internal/alert"
	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

const stateVersion = 3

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
}

// loadState는 상태 파일을 읽는다. 파일이 손상되었으면 옆에 보관하고 corrupt=true를 돌려준다.
func loadState(path string) (st persisted, corrupt bool, err error) {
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
	if json.Unmarshal(b, &st) != nil || st.Version != stateVersion || st.Alerts == nil || st.Repos == nil {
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

// PrivateRepos는 마지막 조회에서 Private이었던 저장소를 돌려준다. guard 명령이 사용한다.
// 공개 여부는 언제든 바뀔 수 있으므로 "Public이었다"는 기록은 제공하지 않는다.
func PrivateRepos(path string) (map[string]bool, error) {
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
			Owner   string `json:"owner"`
			Name    string `json:"name"`
			Private bool   `json:"private"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	for _, r := range st.Repos {
		if r.Private {
			out[model.RepoRef{Owner: r.Owner, Name: r.Name}.Key()] = true
		}
	}
	return out, nil
}
