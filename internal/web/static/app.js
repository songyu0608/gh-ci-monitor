// 대시보드 화면. API에서 받은 문자열은 모두 textContent로만 넣는다.
"use strict";

const $ = (id) => document.getElementById(id);
const SVG = "http://www.w3.org/2000/svg";
const LIVE_POLL_MS = 15000;
const DEMO_POLL_MS = 5000;
const { mode, session } = document.documentElement.dataset;
const isStatic = mode === "static";
const isDemo = mode === "demo" || isStatic;
const deployFailed = (d) => d.state === "failure" || d.state === "error";

const FILTERS = [
  ["all", () => true],
  ["attention", (r) => r.health === "failing" || !confirmed(r) || r.deployments.some(deployFailed)],
  ["running", (r) => r.running],
];
const ICONS = {
  failing: "M4 4l8 8M12 4l-8 8", error: "M8 3v6M8 12v1", passing: "M3 8.5l3.5 3.5L13 4.5",
  unconfirmed: "M5.8 6a2.3 2.3 0 1 1 3.4 2C8.3 8.6 8 9 8 9.8M8 12.6v.1", active: "M13 8a5 5 0 1 1-2.2-4.1", unknown: "M4 8h8", chev: "M3 5.5l5 5 5-5",
  moon: "M13 9.6A5.4 5.4 0 1 1 6.4 3a4.4 4.4 0 0 0 6.6 6.6z", sun: "M10.6 8a2.6 2.6 0 1 1-5.2 0 2.6 2.6 0 0 1 5.2 0M8 1.6v.8M8 13.6v.8M1.6 8h.8M13.6 8h.8M3.5 3.5l.5.5M12 12l.5.5M12.5 3.5l-.5.5M4 12l-.5.5",
};

// confirmed는 지금 상태를 믿을 수 있는지 판단한다. 조회가 끊긴 이전 데이터나 미확인 워크플로가 있으면 정상으로 취급하지 않는다.
const stale = (r) => connectionLost || r.stale;
const confirmed = (r) => !stale(r) && !r.error && r.health !== "unconfirmed" && Boolean(r.fetched_at);

let snap = null;
let receivedAt = 0;
let filter = "all";
let connectionLost = false;
let sessionChanged = false;
let loadSequence = 0;
let knownEvents = null;
let refreshState = "idle";
const open = new Set();

// t는 현재 언어의 문구를 돌려준다. 복수형이 있는 문구는 n으로 고른다.
function t(key, params = {}) {
  let text = MESSAGES[prefs.lang][key] ?? key;
  if (typeof text === "object") text = text[new Intl.PluralRules(prefs.lang).select(params.n)] ?? text.other;
  return text.replace(/\{(\w+)\}/g, (_, name) => params[name] ?? "");
}
// label은 GitHub가 새로운 상태 값을 추가하면 원래 값을 그대로 보여 준다.
const label = (group, value) => (`${group}.${value}` in MESSAGES[prefs.lang] ? t(`${group}.${value}`) : value);
const message = (m) => (`msg.${m.code}` in MESSAGES[prefs.lang] ? t(`msg.${m.code}`, { arg: m.arg ?? "" }) : `${m.code} ${m.arg ?? ""}`);
const number = (n) => n.toLocaleString(prefs.lang);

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
const link = (url, text, id) => (/^https?:\/\//.test(url || "") ? el("a", { id: encodeURIComponent(id), href: url, target: "_blank", rel: "noopener noreferrer" }, text) : text);

// 정적 데모는 만든 시각에 멈춰 있어야 하므로 실제 시계를 쓰지 않는다.
function now() {
  const base = Date.parse(snap.generated_at);
  return snap.static ? base : base + (performance.now() - receivedAt);
}

function ago(iso) {
  const min = Math.floor((now() - Date.parse(iso)) / 60000);
  if (min < 1) return t("time.now");
  if (min < 60) return t("time.minutes", { n: min });
  if (min < 60 * 24) return t("time.hours", { n: Math.floor(min / 60) });
  return t("time.days", { n: Math.floor(min / 1440) });
}

function duration(sec) {
  if (sec < 60) return t("duration.s", { s: sec });
  const min = Math.floor(sec / 60);
  if (min < 60) return sec % 60 ? t("duration.ms", { m: min, s: sec % 60 }) : t("duration.m", { m: min });
  const h = Math.floor(min / 60);
  return min % 60 ? t("duration.hm", { h, m: min % 60 }) : t("duration.h", { h });
}

const roughly = (sec) => duration(sec < 60 ? sec : Math.round(sec / 60) * 60);

function outcome(run) {
  if (run.status !== "completed") return "active";
  if (run.conclusion === "success") return "success";
  return ["failure", "timed_out", "startup_failure"].includes(run.conclusion) ? "failure" : "neutral";
}

const runLabel = (run) => (run.status === "completed" ? label("conclusion", run.conclusion) : run.status === "in_progress" ? t("run.active") : t("run.queued"));
const runSeconds = (run) => Math.max(0, Math.round(((run.completed_at ? Date.parse(run.completed_at) : now()) - Date.parse(run.started_at)) / 1000));
const percent = (rate) => (rate === null ? "–" : `${rate === 1 ? 100 : Math.min(99.9, rate * 100).toFixed(rate > 0.99 ? 1 : 0)}%`);

function causes(run) {
  if (!run.jobs_loaded) return [t("cause.notLoaded")];
  const jobs = (run.failed_jobs || []).map((j) => [j.name, ...j.failed_steps.map((s) => s.name)].join(" > "));
  if (run.jobs_truncated) return [...jobs, t("cause.partial")];
  return jobs.length ? jobs : [t("cause.noJobs")];
}

function renderHeadline() {
  const repos = snap.repos;
  const failing = repos.filter((r) => r.health === "failing");
  const doubtful = repos.filter((r) => r.health !== "failing" && !confirmed(r));
  const pending = repos.filter((r) => !r.error && (r.stale || !r.fetched_at));
  let text;
  if (repos.length && pending.length === repos.length) text = t("headline.waiting");
  else if (failing.length) text = t("headline.failing", { n: failing.length, total: repos.length });
  else if (doubtful.length) text = t("headline.unconfirmed", { n: doubtful.length, total: repos.length });
  else text = t("headline.clear", { n: repos.length });
  $("headline").textContent = text;
  const names = pending.length === repos.length ? "" : doubtful.map((r) => r.name).join(", ");
  $("doubt").textContent = names && failing.length ? t("doubt.others", { n: doubtful.length, names }) : names;
  document.title = failing.length ? `${t("title.failing", { n: failing.length })} - gh-ci-monitor` : "gh-ci-monitor";

  const items = [];
  for (const r of failing) {
    for (const w of r.workflows.filter((x) => x.health === "failing")) {
      items.push([w.latest.completed_at, el("li", {},
        el("div", {}, el("button", { type: "button", id: `go-${r.key}-${w.id}`, onclick: () => reveal(r.key) }, r.name), el("p", { class: "sub" }, `${w.name} #${w.latest.number}`)),
        el("div", { class: "cause" }, causes(w.latest).slice(0, 3).map((c) => el("p", {}, el("b", {}, c))), el("p", { class: "sub" }, w.latest.title)),
        el("time", { datetime: w.latest.completed_at }, link(w.latest.url, t("incident.failed", { ago: ago(w.latest.completed_at) }), `incident-run-${r.key}-${w.latest.id}`)))]);
    }
  }
  for (const r of repos) {
    for (const d of r.deployments.filter(deployFailed)) {
      items.push([d.updated_at, el("li", {},
        el("div", {}, el("button", { type: "button", id: `go-${r.key}-d${d.id}`, onclick: () => reveal(r.key) }, r.name), el("p", { class: "sub" }, t("incident.deploy"))),
        el("div", { class: "cause" }, el("p", {}, el("b", {}, t("incident.deployState", { env: d.environment, state: label("deploy", d.state) }))), el("p", { class: "sub" }, d.ref)),
        el("time", { datetime: d.updated_at }, link(d.url, t("incident.failed", { ago: ago(d.updated_at) }), `incident-deploy-${r.key}-${d.id}`)))]);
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
  if (!runs.length) return el("span", { class: "none" }, repo.error && !repo.fetched_at ? t("strip.noData") : t("strip.noRuns"));
  // 워크플로마다 평소 시간이 다르므로 같은 워크플로 안에서 높이를 비교한다.
  const longest = {};
  for (const r of runs) longest[r.workflow_id] = Math.max(longest[r.workflow_id] || 1, runSeconds(r));
  const failed = runs.filter((r) => outcome(r) === "failure").length;
  return el("span", { class: "strip", role: "img", "aria-label": t("strip.label", { n: runs.length, failed }) },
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
  tip.replaceChildren(el("b", {}, `${run.workflow} #${run.number} ${runLabel(run)}`), t("time.runSummary", { duration: duration(runSeconds(run)), ago: ago(run.started_at) }), el("br"), run.title);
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
  return state(kind, label("deploy", d.state));
}

function repoState(r) {
  // 이전 데이터의 "정상"은 지금도 정상이라는 뜻이 아니므로 초록색으로 표시하지 않는다.
  if (stale(r) && r.health === "passing") return state("unconfirmed", t("row.wasPassing"));
  // 실행은 있지만 취소 등으로 성공이나 실패가 정해지지 않은 경우를 "기록 없음"과 구분한다.
  if (r.health === "unknown" && r.runs.length) return state("unknown", t("detail.noConclusive"));
  return state(r.health, label("health", r.health));
}

function repoRow(r) {
  const isOpen = open.has(r.key);
  const deploys = r.deployments.length
    ? el("span", { class: "deploys" }, r.deployments.slice(0, 3).map((d) => el("span", { class: "deploy" }, el("span", { class: "env" }, d.environment), deployState(d))))
    : el("span", { class: "none" }, r.deployments_error ? t("row.deployError") : r.fetched_at ? t("row.noDeploys") : "");
  return el("article", { class: "repo" },
    el("button", { type: "button", class: "row", id: `row-${r.key}`, "aria-expanded": String(isOpen), onclick: () => { if (!open.delete(r.key)) open.add(r.key); render(); } },
      el("span", { class: "who" },
        el("span", { class: "name" }, el("span", { class: "owner" }, `${r.owner}/`), r.name),
        el("span", { class: "meta" }, repoState(r), r.running && state("active", t("run.running")), r.branch && el("span", {}, r.branch), r.visibility === "private" && el("span", { class: "tag" }, t("row.private")), stale(r) && el("span", { class: "tag" }, t("row.stale")))),
      strip(r),
      el("span", {}, el("span", { class: "figure" }, percent(r.success_rate)), el("small", {}, t("row.successRate"))),
      el("span", {}, el("span", { class: "figure" }, r.median_duration_sec === null ? "–" : roughly(r.median_duration_sec)), el("small", {}, t("row.duration"))),
      deploys,
      icon("chev", "chev")),
    isOpen && detail(r));
}

const head = (...cols) => el("thead", {}, el("tr", {}, cols.map((c) => (Array.isArray(c) ? el("th", { class: "num", scope: "col" }, c[0]) : el("th", { scope: "col" }, c)))));

function detail(r) {
  const parts = [];
  if (r.error) parts.push(el("p", { class: "problem" }, message(r.error), r.fetched_at && el("br"), r.fetched_at && t("detail.staleSince", { ago: ago(r.fetched_at) })));
  if (r.workflows.length) {
    parts.push(el("section", {}, el("h3", {}, t("detail.workflows")), el("div", { class: "scroll" }, el("table", {},
      head(t("col.name"), t("col.status"), [t("col.successRate")], [t("col.counted")], [t("col.median")]),
      el("tbody", {}, r.workflows.map((w) => el("tr", {},
        el("td", {}, w.name || t("detail.unknownWorkflows")),
        el("td", { class: "nowrap" }, state(w.health, w.health === "unknown" ? t("detail.noConclusive") : label("health", w.health)), w.running && " ", w.running && state("active", t("run.running"))),
        el("td", { class: "num" }, percent(w.success_rate)),
        el("td", { class: "num" }, `${w.succeeded}/${w.conclusive}`),
        el("td", { class: "num" }, w.median_duration_sec === null ? "–" : duration(w.median_duration_sec)))))))));
  }
  if (r.runs.length) {
    parts.push(el("section", {}, el("h3", {}, t("detail.runs")), el("div", { class: "scroll" }, el("table", {},
      head(t("col.result"), t("col.run"), t("col.change"), [t("col.duration")], [t("col.started")]),
      el("tbody", {}, r.runs.slice(0, 12).map((run) => {
        const kind = { success: "passing", failure: "failing", active: "active", neutral: "unknown" }[outcome(run)];
        return el("tr", {},
          el("td", { class: "nowrap" }, state(kind, runLabel(run))),
          el("td", { class: "nowrap" }, link(run.url, `${run.workflow} #${run.number}`, `run-${r.key}-${run.id}`), run.attempt > 1 && ` (${t("detail.attempt", { n: run.attempt })})`),
          el("td", {}, run.title, el("div", { class: "meta" }, `${run.actor} ${run.sha.slice(0, 7)}`), outcome(run) === "failure" && causes(run).map((c) => el("div", { class: "steps" }, c))),
          el("td", { class: "num" }, duration(runSeconds(run))),
          el("td", { class: "num" }, ago(run.started_at)));
      }))))));
  }
  if (r.deployments_error) parts.push(el("p", { class: "problem" }, message(r.deployments_error)));
  if (r.fetched_at && !r.deployments.length && !r.deployments_error) {
    parts.push(el("p", { class: "none" }, t("detail.noDeploys")));
  }
  if (r.deployments.length) {
    parts.push(el("section", {}, el("h3", {}, t("detail.deploys")), el("div", { class: "scroll" }, el("table", {},
      head(t("col.environment"), t("col.status"), t("col.version"), t("col.source"), t("col.actor"), [t("col.updated")]),
      el("tbody", {}, r.deployments.map((d) => el("tr", {},
        el("td", {}, link(d.url, d.environment, `deploy-${r.key}-${d.id}`)), el("td", {}, deployState(d), d.detail && el("div", { class: "meta" }, message(d.detail))),
        el("td", {}, d.sha ? `${d.ref} (${d.sha.slice(0, 7)})` : "–"), el("td", {}, d.source === "actions" ? t("detail.viaActions") : t("detail.viaGitHub")), el("td", {}, d.creator || "–"), el("td", { class: "num" }, d.sha ? ago(d.updated_at) : "–"))))))));
  }
  if (r.url) parts.push(el("p", {}, link(r.url, t("detail.openRepo"), `repo-${r.key}`)));
  if (!parts.length) parts.push(el("p", { class: "none" }, t("detail.empty")));
  return el("div", { class: "detail" }, parts);
}

const severity = (r) => ({ failing: 0, error: 1, unconfirmed: 2, passing: stale(r) ? 2 : 3, unknown: 4 })[r.health] * 2 + (r.running ? 0 : 1);

function renderBoard() {
  $("filters").replaceChildren(...FILTERS.map(([id, test]) => el("button", { type: "button", id: `f-${id}`, "aria-pressed": String(filter === id), onclick: () => { filter = id; render(); } }, t(`filter.${id}`, { n: snap.repos.filter(test).length }))));
  const shown = snap.repos.filter(FILTERS.find((f) => f[0] === filter)[1]);
  shown.sort((a, b) => severity(a) - severity(b)); // 정렬은 안정적이므로 같은 등급은 등록 순서를 유지한다
  $("repos").replaceChildren(...(shown.length ? shown.map(repoRow) : [el("p", { class: "empty" }, t("filter.empty"))]));
}

function eventText(e) {
  const where = e.kind === "deploy_failure" ? e.environment : `${e.workflow} #${e.run_number}`;
  return [e.kind === "ci_recovery" ? "passing" : "failing", label("event", e.kind), where];
}

function renderEvents() {
  $("events").replaceChildren(...(snap.events.length ? snap.events.slice(0, 20).map((e) => {
    const [kind, title, where] = eventText(e);
    const jobs = (e.failed_jobs || []).map((j) => [j.name, ...j.failed_steps.map((s) => s.name)].join(" > "));
    return el("li", {}, el("p", {}, state(kind, title), " ", link(e.url, e.repo.split("/")[1], `event-${e.id}`)), el("p", {}, `${where}, ${ago(e.occurred_at)}`), jobs.map((j) => el("p", {}, j)));
  }) : [el("li", {}, t("events.empty"))]));
}

function renderNotices() {
  const list = [];
  const add = (text, bad) => list.push(el("p", { class: `notice${bad ? " bad" : ""}` }, text));
  if (sessionChanged) add(t("notice.sessionChanged"), true);
  else if (connectionLost) add(snap ? t("notice.lost") : t("notice.loadFailed"), true);
  if (snap) {
    if (snap.demo) add(snap.static ? t("notice.demoStatic") : t("notice.demo"));
    if (snap.paused_until) add(t("notice.paused", { time: new Date(snap.paused_until).toLocaleTimeString(prefs.lang) }), true);
    for (const e of snap.notify_errors || []) add(t("notice.alertFailed", { channel: e.channel, reason: message(e.message) }), true);
  }
  $("notices").replaceChildren(...list);
}

// renderChrome은 데이터와 관계없는 고정 문구와 언어, 테마 버튼을 그린다.
function renderChrome() {
  for (const node of document.querySelectorAll("[data-i18n]")) node.textContent = t(node.dataset.i18n);
  for (const node of document.querySelectorAll("[data-i18n-label]")) node.setAttribute("aria-label", t(node.dataset.i18nLabel));
  for (const node of document.querySelectorAll("[data-lang]")) node.setAttribute("aria-pressed", String(node.dataset.lang === prefs.lang));
  const target = prefs.theme === "dark" ? "light" : "dark";
  $("theme").replaceChildren(icon(target === "dark" ? "moon" : "sun"), el("span", {}, t(`theme.${target}`)));
  $("theme").setAttribute("aria-label", target === "dark" ? t("theme.toDark") : t("theme.toLight"));
  $("theme").title = $("theme").getAttribute("aria-label");
}

function renderHeader() {
  const interval = t("header.interval", { interval: duration(snap.poll_interval_sec) });
  const quota = snap.rate_limit && t("header.quota", { remaining: number(snap.rate_limit.remaining), limit: number(snap.rate_limit.limit) });
  $("updated").replaceChildren(...(snap.static ? [] : [interval, quota].filter(Boolean).map((x) => el("span", {}, x))));
  $("refresh").hidden = isStatic || sessionChanged;
  $("refresh").disabled = refreshState !== "idle";
  $("refresh").textContent = t(`refresh.${refreshState}`);
  $("notify").hidden = isStatic || sessionChanged || !("Notification" in window) || Notification.permission !== "default";
}

function render() {
  const focused = document.activeElement?.id;
  hideTip();
  renderChrome();
  renderNotices();
  if (!snap) {
    $("headline").textContent = connectionLost ? t("headline.loadFailed") : t("loading");
    return;
  }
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
    const [, title, where] = eventText(e);
    try {
      new Notification(`${title}: ${e.repo}`, { body: where, tag: e.id });
    } catch {
      return; // 알림 생성을 지원하지 않는 브라우저에서도 상태 조회는 계속한다.
    }
  }
}

// 첫 응답도 모드의 근거로 쓰지 않는다. 정적 내보내기만 실행 ID 없이 읽을 수 있다.
class SessionChanged extends Error {}

async function request(path, method = "GET") {
  if (isStatic && method === "GET") return fetch(`api/${path}`, { cache: "no-store" });
  if (!session || (mode !== "demo" && mode !== "private")) throw new SessionChanged();
  const headers = { "X-GHCM-Session": session };
  if (method === "POST") headers["X-GHCM-Request"] = "1";
  const res = await fetch(`api/${mode}/${path}`, { method, headers, cache: "no-store" });
  if (res.status === 409) throw new SessionChanged();
  if ((res.ok || res.status === 429) && res.headers.get("X-GHCM-Session") !== session) throw new SessionChanged();
  return res;
}

function disconnected(err) {
  connectionLost = true;
  if (err instanceof SessionChanged) sessionChanged = true;
  render();
}

async function load() {
  if (sessionChanged) return;
  const sequence = ++loadSequence;
  let next;
  try {
    const res = await request("snapshot.json");
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    next = await res.json();
    if (next.demo !== isDemo || next.static !== isStatic) throw new SessionChanged();
  } catch (err) {
    if (sequence === loadSequence) disconnected(err);
    return;
  }
  if (sequence !== loadSequence) return;
  snap = next;
  receivedAt = performance.now();
  connectionLost = false;
  render();
  announce();
}

async function loop() {
  if (refreshState === "idle") await load();
  if (!isStatic && !sessionChanged) setTimeout(loop, mode === "demo" ? DEMO_POLL_MS : LIVE_POLL_MS);
}

$("refresh").addEventListener("click", async () => {
  if (!snap || isStatic || sessionChanged) return;
  ++loadSequence; // 수동 조회 직전에 시작한 자동 조회의 결과는 버린다.
  const show = (next) => { refreshState = next; renderHeader(); };
  show("busy");
  try {
    const res = await request("refresh", "POST");
    if (res.status === 429) show("recent");
    else if (!res.ok) throw new Error(`HTTP ${res.status}`);
  } catch (err) {
    show("failed");
    disconnected(err);
  }
  if (!sessionChanged) setTimeout(() => { refreshState = "idle"; load(); }, 3000);
});
for (const button of document.querySelectorAll("[data-lang]")) {
  button.addEventListener("click", () => { prefs.setLang(button.dataset.lang); render(); });
}
$("theme").addEventListener("click", () => { prefs.setTheme(prefs.theme === "dark" ? "light" : "dark"); renderChrome(); });
prefs.onSystemTheme(renderChrome);
$("notify").addEventListener("click", async () => { await Notification.requestPermission(); renderHeader(); });
addEventListener("scroll", hideTip, { passive: true });
render();
loop();
