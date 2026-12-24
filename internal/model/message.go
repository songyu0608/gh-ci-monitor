package model

import (
	"errors"
	"strings"
)

// Message는 사용자에게 보여 줄 상태 설명이다. 화면은 Code로 번역문을 고르고, CLI와 로그는 String의 한국어를 쓴다.
type Message struct {
	Code string `json:"code"`
	Arg  string `json:"arg,omitempty"`
}

const (
	MsgUnknown              = "unknown"
	MsgAuth                 = "auth"
	MsgForbidden            = "forbidden"
	MsgNotFound             = "not_found"
	MsgHTTPStatus           = "http_status"
	MsgNetwork              = "network"
	MsgBadResponse          = "bad_response"
	MsgRateLimited          = "rate_limited"
	MsgDeploymentsForbidden = "deployments_forbidden"
	MsgWorkflowList         = "workflow_list"
	MsgWorkflowMissing      = "workflow_missing"
	MsgRunsFailed           = "runs_failed"
	MsgRunsMissing          = "runs_missing"
	MsgJobsFailed           = "jobs_failed"
	MsgJobsPartial          = "jobs_partial"
	MsgJobMissing           = "job_missing"
	MsgResultUnknown        = "result_unknown"
	MsgHookURL              = "hook_url"
	MsgHookNetwork          = "hook_network"
	MsgHookStatus           = "hook_status"
)

// Messages는 코드별 한국어 문구다. web 패키지의 테스트가 모든 언어에 번역이 있는지 확인한다.
var Messages = map[string]string{
	MsgUnknown:              "{arg}",
	MsgAuth:                 "토큰이 유효하지 않거나 만료되었습니다",
	MsgForbidden:            "권한이 부족합니다. 토큰의 읽기 권한과 조직의 SSO 승인을 확인하세요",
	MsgNotFound:             "저장소를 찾을 수 없습니다. 이름과 토큰의 저장소 접근 범위를 확인하세요",
	MsgHTTPStatus:           "GitHub API가 HTTP {arg}로 응답했습니다",
	MsgNetwork:              "GitHub에 연결하지 못했습니다: {arg}",
	MsgBadResponse:          "GitHub 응답을 해석하지 못했습니다: {arg}",
	MsgRateLimited:          "GitHub API 요청 한도에 도달했습니다",
	MsgDeploymentsForbidden: "배포 조회 권한이 없습니다. 토큰에 Deployments 읽기 권한을 추가하세요",
	MsgWorkflowList:         "워크플로 목록을 조회하지 못했습니다",
	MsgWorkflowMissing:      "활성 워크플로 \"{arg}\"을(를) 찾을 수 없습니다",
	MsgRunsFailed:           "워크플로 실행을 조회하지 못했습니다",
	MsgRunsMissing:          "배포 워크플로의 실행을 찾지 못했습니다",
	MsgJobsFailed:           "배포 Job을 조회하지 못했습니다",
	MsgJobsPartial:          "Job이 많아 일부만 조회했습니다. 조회하지 못한 배포 Job이 있을 수 있습니다",
	MsgJobMissing:           "실행에 Job \"{arg}\"이(가) 없습니다",
	MsgResultUnknown:        "배포 Job 또는 단계의 결과를 확인할 수 없습니다",
	MsgHookURL:              "Webhook URL 형식이 올바르지 않습니다",
	MsgHookNetwork:          "연결하지 못했습니다: {arg}",
	MsgHookStatus:           "HTTP {arg} 응답을 받았습니다",
}

func (m Message) IsZero() bool { return m.Code == "" }

func (m Message) String() string { return strings.ReplaceAll(Messages[m.Code], "{arg}", m.Arg) }

// Problem은 사용자에게 설명할 수 있는 오류다.
type Problem struct{ Msg Message }

func NewProblem(code, arg string) *Problem { return &Problem{Message{code, arg}} }

func (p *Problem) Error() string    { return p.Msg.String() }
func (p *Problem) Message() Message { return p.Msg }

type messager interface {
	error
	Message() Message
}

// MessageOf는 오류를 화면에 보여 줄 메시지로 바꾼다.
func MessageOf(err error) Message {
	if m, ok := errors.AsType[messager](err); ok {
		return m.Message()
	}
	return Message{MsgUnknown, err.Error()}
}

// NotifyError는 알림 채널의 마지막 전송 오류다.
type NotifyError struct {
	Channel string  `json:"channel"`
	Message Message `json:"message"`
}
