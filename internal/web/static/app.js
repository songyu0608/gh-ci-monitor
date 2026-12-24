// 대시보드 화면. API에서 받은 문자열은 모두 textContent로만 넣는다.
"use strict";

const $ = (id) => document.getElementById(id);
const SVG = "http://www.w3.org/2000/svg";
const LIVE_POLL_MS = 15000;
const DEMO_POLL_MS = 5000;

const HEALTH = { failing: "실패", passing: "정상", unknown: "실행 기록 없음", unconfirmed: "미확인", error: "조회 실패" };
const CONCLUSION = {
  success: "성공", failure: "실패", timed_out: "시간 초과", startup_failure: "시작 실패", cancelled: "취소",
  skipped: "건너뜀", neutral: "중립", action_required: "승인 필요", stale: "만료",
};
const DEPLOY = { success: "성공", failure: "실패", error: "오류", in_progress: "진행 중", queued: "대기", pending: "대기", inactive: "비활성", skipped: "건너뜀", cancelled: "취소", unconfirmed: "미확인" };
const FILTERS = [
  ["all", "전체", () => true],
  ["failing", "문제 있음", (r) => r.health === "failing" || !confirmed(r)],
  ["running", "실행 중", (r) => r.running],
];
const ICONS = {
  failing: "M4 4l8 8M12 4l-8 8", error: "M8 3v6M8 12v1", passing: "M3 8.5l3.5 3.5L13 4.5",
  unconfirmed: "M5.8 6a2.3 2.3 0 1 1 3.4 2C8.3 8.6 8 9 8 9.8M8 12.6v.1", active: "M13 8a5 5 0 1 1-2.2-4.1", unknown: "M4 8h8", chev: "M3 5.5l5 5 5-5",
};

// confirmed는 지금 상태를 믿을 수 있는지 판단한다. 조회가 끊긴 이전 데이터나 미확인 워크플로가 있으면 정상으로 취급하지 않는다.
const confirmed = (r) => !r.stale && !r.error && r.health !== "unconfirmed" && Boolean(r.fetched_at);

let snap = null;
let receivedAt = 0;
let filter = "all";
let connectionLost = false;
let knownEvents = null;
const open = new Set();

// el은 DOM 요소를 만든다. 문자열 자식은 텍스트 노드가 되므로 HTML로 해석되지 않는다.
function el(tag, attrs = {}, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v === true ? "" : v);
  }
  node.append(...children.flat().filter((c) => c !== null && c !== undefined && c !== false && c !== ""));
  return node;
}

function icon(name, cls) {
  const svg = document.createElementNS(SVG, "svg");
  const path = document.createElementNS(SVG, "path");
  for (const [k, v] of Object.entries({ viewBox: "0 0 16 16", fill: "none", stroke: "currentColor", "stroke-width": "2.4", "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true" })) svg.setAttribute(k, v);
  if (cls) svg.setAttribute("class", cls);
  path.setAttribute("d", ICONS[name]);
  svg.append(path);
  return svg;
}

const state = (kind, label) => el("span", { class: `state ${kind}` }, icon(kind), label);
const link = (url, text) => (/^https?:\/\//.test(url || "") ? el("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, text) : text);

// 정적 데모는 만든 시각에 멈춰 있어야 하므로 실제 시계를 쓰지 않는다.
function now() {
  const base = Date.parse(snap.generated_at);
  return snap.static ? base : base + (performance.now() - receivedAt);
}

function ago(iso) {
  const min = Math.floor((now() - Date.parse(iso)) / 60000);
  if (min < 1) return "방금";
  if (min < 60) return `${min}분 전`;
  if (min < 60 * 24) return `${Math.floor(min / 60)}시간 전`;
  return `${Math.floor(min / 1440)}일 전`;
}

function duration(sec) {
  if (sec < 60) return `${sec}초`;
  const min = Math.floor(sec / 60);
  if (min < 60) return sec % 60 ? `${min}분 ${sec % 60}초` : `${min}분`;
  return min % 60 ? `${Math.floor(min / 60)}시간 ${min % 60}분` : `${Math.floor(min / 60)}시간`;
}

const roughly = (sec) => duration(sec < 60 ? sec : Math.round(sec / 60) * 60);

function outcome(run) {
  if (run.status !== "completed") return "active";
  if (run.conclusion === "success") return "success";
  return ["failure", "timed_out", "startup_failure"].includes(run.conclusion) ? "failure" : "neutral";
}

const runLabel = (run) => (run.status === "completed" ? CONCLUSION[run.conclusion] || run.conclusion : run.status === "in_progress" ? "진행 중" : "대기");
const runSeconds = (run) => Math.max(0, Math.round(((run.completed_at ? Date.parse(run.completed_at) : now()) - Date.parse(run.started_at)) / 1000));
const percent = (rate) => (rate === null ? "–" : `${rate === 1 ? 100 : Math.min(99.9, rate * 100).toFixed(rate > 0.99 ? 1 : 0)}%`);

function causes(run) {
  if (!run.jobs_loaded) return ["실패한 Job을 조회하지 못했습니다"];
  const jobs = (run.failed_jobs || []).map((j) => [j.name, ...j.failed_steps.map((s) => s.name)].join(" > "));
  if (run.jobs_truncated) return [...jobs, "Job이 많아 일부만 조회했습니다"];
  return jobs.length ? jobs : ["실패한 Job이 없습니다. 워크플로 파일 오류일 수 있습니다"];
}

function renderHeadline() {
  const repos = snap.repos;
  const failing = repos.filter((r) => r.health === "failing");
  const doubtful = repos.filter((r) => r.health !== "failing" && !confirmed(r));
  const pending = repos.filter((r) => !r.error && (r.stale || !r.fetched_at));
  let text;
  if (repos.length && pending.length === repos.length) text = "첫 조회를 기다리는 중입니다";
  else if (failing.length) text = `저장소 ${repos.length}개 중 ${failing.length}개에서 CI가 실패하고 있습니다`;
  else if (doubtful.length) text = `저장소 ${repos.length}개 중 ${doubtful.length}개의 현재 상태를 확인하지 못했습니다`;
  else text = `저장소 ${repos.length}개에 실패한 CI가 없습니다`;
  $("headline").textContent = text;
  $("doubt").textContent = failing.length && doubtful.length ? `다른 ${doubtful.length}개는 현재 상태를 확인하지 못했습니다: ${doubtful.map((r) => r.name).join(", ")}` : doubtful.length && pending.length !== repos.length ? doubtful.map((r) => r.name).join(", ") : "";
  document.title = failing.length ? `(${failing.length}) 실패 - gh-ci-monitor` : "gh-ci-monitor";

  const items = [];
  for (const r of failing) {
    for (const w of r.workflows.filter((x) => x.health === "failing")) {
      items.push([w.latest.completed_at, el("li", {},
        el("div", {}, el("button", { type: "button", id: `go-${r.key}-${w.id}`, onclick: () => reveal(r.key) }, r.name), el("p", { class: "sub" }, `${w.name} #${w.latest.number}`)),
        el("div", { class: "cause" }, causes(w.latest).slice(0, 3).map((c) => el("p", {}, el("b", {}, c))), el("p", { class: "sub" }, w.latest.title)),
        el("time", { datetime: w.latest.completed_at }, link(w.latest.url, `${ago(w.latest.completed_at)} 실패`)))]);
    }
  }
  for (const r of repos) {
    for (const d of r.deployments.filter((x) => x.state === "failure" || x.state === "error")) {
      items.push([d.updated_at, el("li", {},
        el("div", {}, el("button", { type: "button", id: `go-${r.key}-d${d.id}`, onclick: () => reveal(r.key) }, r.name), el("p", { class: "sub" }, "배포")),
        el("div", { class: "cause" }, el("p", {}, el("b", {}, `${d.environment} 배포 ${DEPLOY[d.state]}`)), el("p", { class: "sub" }, d.ref)),
        el("time", { datetime: d.updated_at }, link(d.url, `${ago(d.updated_at)} 실패`)))]);
    }
  }
  items.sort((a, b) => Date.parse(b[0]) - Date.parse(a[0]));
  $("incidents").replaceChildren(...items.map((i) => i[1]));
}

function reveal(key) {
  filter = "all";
  open.add(key);
  render();
  const row = document.getElementById(`row-${key}`);
  row.focus({ preventScroll: true });
  row.scrollIntoView({ block: "start", behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
}

function strip(repo) {
  const runs = repo.runs.slice(0, 26).reverse();
  if (!runs.length) return el("span", { class: "none" }, repo.error && !repo.fetched_at ? "데이터 없음" : "실행 기록 없음");
  // 워크플로마다 평소 시간이 다르므로 같은 워크플로 안에서 높이를 비교한다.
  const longest = {};
  for (const r of runs) longest[r.workflow_id] = Math.max(longest[r.workflow_id] || 1, runSeconds(r));
  const failed = runs.filter((r) => outcome(r) === "failure").length;
  return el("span", { class: "strip", role: "img", "aria-label": `최근 실행 ${runs.length}회 중 실패 ${failed}회. 자세한 내용은 펼친 표에 있습니다` },
    runs.map((r) => {
      const fill = el("i");
      fill.style.height = `${Math.round((runSeconds(r) / longest[r.workflow_id]) * 78)}%`;
      const bar = el("span", { class: `bar ${outcome(r)}` }, fill);
      bar.addEventListener("pointerenter", (e) => showTip(e, r));
      bar.addEventListener("pointerleave", hideTip);
      return bar;
    }));
}

function showTip(e, run) {
  const tip = $("tip");
  tip.replaceChildren(el("b", {}, `${run.workflow} #${run.number} ${runLabel(run)}`), `${duration(runSeconds(run))}, ${ago(run.started_at)} 시작`, el("br"), run.title);
  tip.hidden = false;
  const box = e.currentTarget.getBoundingClientRect();
  const left = Math.min(Math.max(8, box.left + box.width / 2 - tip.offsetWidth / 2), innerWidth - tip.offsetWidth - 8);
  const above = box.top - tip.offsetHeight - 8;
  tip.style.left = `${left}px`;
  tip.style.top = `${above > 8 ? above : box.bottom + 8}px`;
}
const hideTip = () => { $("tip").hidden = true; };

function deployState(d) {
  const kind = { success: "passing", failure: "failing", error: "failing", in_progress: "active", unconfirmed: "unconfirmed" }[d.state] || "unknown";
  return state(kind, DEPLOY[d.state] || d.state);
}

// 이전 데이터의 "정상"은 지금도 정상이라는 뜻이 아니므로 초록색으로 표시하지 않는다.
const repoState = (r) => (r.stale && r.health === "passing" ? state("unconfirmed", "미확인 (이전: 정상)") : state(r.health, HEALTH[r.health]));

function repoRow(r) {
  const isOpen = open.has(r.key);
  const deploys = r.deployments.length
    ? el("span", { class: "deploys" }, r.deployments.slice(0, 3).map((d) => el("span", { class: "deploy" }, el("span", { class: "env" }, d.environment), deployState(d))))
    : el("span", { class: "none" }, r.deployments_error ? "배포 기록 조회 실패" : r.fetched_at ? "GitHub 배포 기록 없음" : "");
  return el("article", { class: "repo" },
    el("button", { type: "button", class: "row", id: `row-${r.key}`, "aria-expanded": String(isOpen), onclick: () => { if (!open.delete(r.key)) open.add(r.key); render(); } },
      el("span", { class: "who" },
        el("span", { class: "name" }, el("span", { class: "owner" }, `${r.owner}/`), r.name),
        el("span", { class: "meta" }, repoState(r), r.running && state("active", "실행 중"), r.branch && el("span", {}, r.branch), r.private && el("span", { class: "tag" }, "Private"), r.stale && el("span", { class: "tag" }, "이전 데이터"))),
      strip(r),
      el("span", {}, el("span", { class: "figure" }, percent(r.success_rate)), el("small", {}, "성공률")),
      el("span", {}, el("span", { class: "figure" }, r.median_duration_sec === null ? "–" : roughly(r.median_duration_sec)), el("small", {}, "실행시간 (최장)")),
      deploys,
      icon("chev", "chev")),
    isOpen && detail(r));
}

const head = (...cols) => el("thead", {}, el("tr", {}, cols.map((c) => (Array.isArray(c) ? el("th", { class: "num", scope: "col" }, c[0]) : el("th", { scope: "col" }, c)))));

function detail(r) {
  const parts = [];
  if (r.error) parts.push(el("p", { class: "problem" }, r.fetched_at ? `${r.error} (${ago(r.fetched_at)} 데이터를 표시하고 있습니다)` : r.error));
  if (r.workflows.length) {
    parts.push(el("section", {}, el("h3", {}, "워크플로"), el("div", { class: "scroll" }, el("table", {},
      head("이름", "상태", ["성공률"], ["집계 실행"], ["실행시간 중앙값"]),
      el("tbody", {}, r.workflows.map((w) => el("tr", {},
        el("td", {}, w.name),
        el("td", { class: "nowrap" }, state(w.health, w.health === "unknown" ? "판정할 실행 없음" : HEALTH[w.health]), w.running && " ", w.running && state("active", "실행 중")),
        el("td", { class: "num" }, percent(w.success_rate)),
        el("td", { class: "num" }, `${w.succeeded}/${w.conclusive}`),
        el("td", { class: "num" }, w.median_duration_sec === null ? "–" : duration(w.median_duration_sec)))))))));
  }
  if (r.runs.length) {
    parts.push(el("section", {}, el("h3", {}, "최근 실행"), el("div", { class: "scroll" }, el("table", {},
      head("결과", "실행", "내용", ["실행시간"], ["시작"]),
      el("tbody", {}, r.runs.slice(0, 12).map((run) => {
        const kind = { success: "passing", failure: "failing", active: "active", neutral: "unknown" }[outcome(run)];
        return el("tr", {},
          el("td", { class: "nowrap" }, state(kind, runLabel(run))),
          el("td", { class: "nowrap" }, link(run.url, `${run.workflow} #${run.number}`), run.attempt > 1 && ` (${run.attempt}회차)`),
          el("td", {}, run.title, el("div", { class: "meta" }, `${run.actor} ${run.sha.slice(0, 7)}`), outcome(run) === "failure" && causes(run).map((c) => el("div", { class: "steps" }, c))),
          el("td", { class: "num" }, duration(runSeconds(run))),
          el("td", { class: "num" }, ago(run.started_at)));
      }))))));
  }
  if (r.deployments_error) parts.push(el("p", { class: "problem" }, r.deployments_error));
  if (r.fetched_at && !r.deployments.length && !r.deployments_error) {
    parts.push(el("p", { class: "none" }, "GitHub 배포 기록이 없어 배포 여부를 알 수 없습니다. CI 성공은 배포 성공을 뜻하지 않습니다. Actions 단계에서 직접 배포한다면 설정의 deploy에 그 단계를 지정하세요"));
  }
  if (r.deployments.length) {
    parts.push(el("section", {}, el("h3", {}, "배포"), el("div", { class: "scroll" }, el("table", {},
      head("환경", "상태", "버전", "확인 방법", "실행한 사람", ["갱신"]),
      el("tbody", {}, r.deployments.map((d) => el("tr", {},
        el("td", {}, link(d.url, d.environment)), el("td", {}, deployState(d), d.detail && el("div", { class: "meta" }, d.detail)),
        el("td", {}, d.sha ? `${d.ref} (${d.sha.slice(0, 7)})` : "–"), el("td", {}, d.source === "actions" ? "Actions 실행" : "GitHub 배포 기록"), el("td", {}, d.creator || "–"), el("td", { class: "num" }, d.sha ? ago(d.updated_at) : "–"))))))));
  }
  if (r.url) parts.push(el("p", {}, link(r.url, "GitHub에서 저장소 열기")));
  if (!parts.length) parts.push(el("p", { class: "none" }, "아직 조회한 데이터가 없습니다"));
  return el("div", { class: "detail" }, parts);
}

const severity = (r) => ({ failing: 0, error: 1, unconfirmed: 2, passing: r.stale ? 2 : 3, unknown: 4 })[r.health] * 2 + (r.running ? 0 : 1);

function renderBoard() {
  $("filters").replaceChildren(...FILTERS.map(([id, label, test]) => el("button", { type: "button", id: `f-${id}`, "aria-pressed": String(filter === id), onclick: () => { filter = id; render(); } }, `${label} ${snap.repos.filter(test).length}`)));
  const shown = snap.repos.filter(FILTERS.find((f) => f[0] === filter)[2]);
  shown.sort((a, b) => severity(a) - severity(b)); // 정렬은 안정적이므로 같은 등급은 등록 순서를 유지한다
  $("repos").replaceChildren(...(shown.length ? shown.map(repoRow) : [el("p", { class: "empty" }, "조건에 맞는 저장소가 없습니다")]));
}

function eventText(e) {
  if (e.kind === "deploy_failure") return ["failing", "배포 실패", e.environment];
  const where = `${e.workflow} #${e.run_number}`;
  return e.kind === "ci_recovery" ? ["passing", "CI 복구", where] : ["failing", "CI 실패", where];
}

function renderEvents() {
  $("events").replaceChildren(...(snap.events.length ? snap.events.slice(0, 20).map((e) => {
    const [kind, label, where] = eventText(e);
    const jobs = (e.failed_jobs || []).map((j) => [j.name, ...j.failed_steps.map((s) => s.name)].join(" > "));
    return el("li", {}, el("p", {}, state(kind, label), " ", link(e.url, e.repo.split("/")[1])), el("p", {}, `${where}, ${ago(e.occurred_at)}`), jobs.map((j) => el("p", {}, j)));
  }) : [el("li", {}, "새로 실패하거나 복구되면 여기에 기록됩니다")]));
}

function renderNotices() {
  const list = [];
  const add = (text, bad) => list.push(el("p", { class: `notice${bad ? " bad" : ""}` }, text));
  if (connectionLost) add(snap ? "모니터에 연결하지 못했습니다. 마지막으로 받은 상태를 표시하고 있습니다. 프로그램이 실행 중인지 확인하세요" : "상태를 불러오지 못했습니다. 프로그램이 실행 중인지 확인하세요", true);
  if (snap) {
    if (snap.demo) add(snap.static ? "공개 데모입니다. 저장소, 사람, 커밋은 모두 가상이며 화면은 만든 시점에 멈춰 있습니다" : "공개 데모입니다. 저장소, 사람, 커밋은 모두 가상입니다. 시작 후 1분 안에 notification-worker가 실패했다가 몇 분 뒤 복구됩니다");
    if (snap.paused_until) add(`GitHub API 요청 한도에 도달해 ${new Date(snap.paused_until).toLocaleTimeString("ko-KR")}까지 조회를 멈췄습니다`, true);
    for (const e of snap.notify_errors || []) add(`알림을 보내지 못했습니다. ${e}. 다음 조회 때 다시 보냅니다`, true);
  }
  $("notices").replaceChildren(...list);
}

function renderHeader() {
  $("updated").textContent = snap.static ? "" : `${duration(snap.poll_interval_sec)}마다 조회${snap.rate_limit ? `, API 한도 ${snap.rate_limit.remaining.toLocaleString()}/${snap.rate_limit.limit.toLocaleString()} 남음` : ""}`;
  $("refresh").hidden = snap.static;
  $("notify").hidden = snap.static || !("Notification" in window) || Notification.permission !== "default";
}

function render() {
  const focused = document.activeElement?.id;
  hideTip();
  renderNotices();
  if (!snap) return;
  renderHeader();
  renderHeadline();
  renderBoard();
  renderEvents();
  // 다시 그린 뒤에도 키보드 위치를 유지한다.
  if (focused && document.activeElement?.id !== focused) document.getElementById(focused)?.focus({ preventScroll: true });
}

function announce() {
  const fresh = knownEvents ? snap.events.filter((e) => !knownEvents.has(e.id)) : [];
  knownEvents = new Set(snap.events.map((e) => e.id));
  if (!("Notification" in window) || Notification.permission !== "granted") return;
  for (const e of fresh.slice(0, 5)) {
    const [, label, where] = eventText(e);
    new Notification(`${label}: ${e.repo}`, { body: where, tag: e.id });
  }
}

async function load() {
  try {
    const res = await fetch("api/snapshot.json", { cache: "no-store" });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    snap = await res.json();
    receivedAt = performance.now();
    connectionLost = false;
    announce();
  } catch (err) {
    console.error(err);
    connectionLost = true;
    if (!snap) $("headline").textContent = "상태를 불러오지 못했습니다";
  }
  render();
}

async function loop() {
  await load();
  if (!snap?.static) setTimeout(loop, snap?.demo ? DEMO_POLL_MS : LIVE_POLL_MS);
}

$("refresh").addEventListener("click", async (e) => {
  const button = e.currentTarget;
  button.disabled = true;
  try {
    const res = await fetch("api/refresh", { method: "POST", headers: { "X-GHCM-Request": "1" } });
    button.textContent = res.ok ? "조회 중" : "방금 조회함";
  } catch {
    button.textContent = "연결 실패";
  }
  setTimeout(() => { load(); button.disabled = false; button.textContent = "지금 조회"; }, 3000);
});
$("notify").addEventListener("click", async () => { await Notification.requestPermission(); renderHeader(); });
addEventListener("scroll", hideTip, { passive: true });
loop();
