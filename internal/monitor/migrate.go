package monitor

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"

	"github.com/songyu0608/gh-ci-monitor/internal/model"
)

type object = map[string]any

// migrate는 상태 파일을 현재 형식으로 읽는다.
//
//	1 → 2: 처리한 실행이 목록에서 시각이 있는 표로, 배포 ID가 숫자에서 문자열로 바뀜
//	2 → 3: 오류 문구가 문자열에서 메시지 코드로 바뀜
//	3 → 4: private(참/거짓)이 visibility(공개, 비공개, 모름)로 바뀜
//	4 → 5: 미전송 알림에 감지 시점의 저장소 전체 공개 판정과 상세 전송 설정을 기록
//	5 → 6: 공개로 확인한 저장소의 ID와 정규 이름을 대기 알림에 기록
func migrate(b []byte, now time.Time) (persisted, error) {
	var st persisted
	var raw object
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // 큰 ID가 float64로 바뀌며 깨지지 않게 한다
	if err := dec.Decode(&raw); err != nil {
		return st, err
	}
	n, _ := raw["version"].(json.Number)
	version, err := n.Int64()
	switch {
	case err != nil || version < 1:
		return st, errors.New("상태 형식 버전이 없습니다")
	case version > stateVersion:
		return st, errNewerState
	}

	repos, _ := raw["repos"].(object)
	alerts, _ := raw["alerts"].(object)
	if repos == nil || alerts == nil {
		return st, errors.New("상태 파일에 필요한 항목이 없습니다")
	}
	if version < 2 {
		for _, v := range alerts {
			upgradeAlerts(v, now)
		}
	}
	for _, v := range repos {
		if r, ok := v.(object); ok && version < 4 {
			upgradeRepo(r)
		}
	}
	raw["version"] = stateVersion

	if b, err = json.Marshal(raw); err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, err
	}
	if version < 6 {
		// v5의 공개 판정은 이전 이름으로 등록한 저장소를 따로 집계했으므로 재사용하지 않는다.
		for i := range st.Pending {
			st.Pending[i].PublicRepoAtDetection = model.RepoIdentity{}
			if version < 5 {
				st.Pending[i].PrivateDetailsAtDetection = false
			}
		}
	}
	return st, nil
}

func upgradeAlerts(v any, now time.Time) {
	a, ok := v.(object)
	if !ok {
		return
	}
	if list, ok := a["seen_runs"].([]any); ok {
		seen := object{}
		for _, key := range list {
			if key, ok := key.(string); ok {
				seen[key] = now // 완료 시각을 모르므로 지금부터 기억 기간을 센다
			}
		}
		a["seen_runs"] = seen
	}
	if list, ok := a["seen_deploys"].([]any); ok {
		for i := range list {
			list[i] = text(list[i])
		}
	}
}

func upgradeRepo(r object) {
	// 이전 형식의 private=false에는 "확인하지 못함"도 섞여 있다. 비공개만 믿고 나머지는 다시 확인한다.
	r["visibility"] = model.VisibilityUnknown
	if private, _ := r["private"].(bool); private {
		r["visibility"] = model.VisibilityPrivate
	}
	delete(r, "private")
	message(r, "error")
	message(r, "deployments_error")
	list, _ := r["deployments"].([]any)
	for _, v := range list {
		if d, ok := v.(object); ok {
			message(d, "detail")
			d["id"] = text(d["id"])
			if d["source"] == nil {
				d["source"] = model.DeployFromGitHub
			}
		}
	}
}

// message는 문자열로 저장된 문구를 메시지로 바꾼다. 아는 문구는 코드를 찾아 번역될 수 있게 한다.
func message(o object, key string) {
	s, ok := o[key].(string)
	if !ok {
		return
	}
	if s == "" {
		delete(o, key)
		return
	}
	o[key] = model.Message{Code: model.MsgUnknown, Arg: s}
	for code, known := range model.Messages {
		if known == s {
			o[key] = model.Message{Code: code}
		}
	}
}

func text(v any) string {
	if n, ok := v.(json.Number); ok {
		return n.String()
	}
	s, _ := v.(string)
	return s
}
