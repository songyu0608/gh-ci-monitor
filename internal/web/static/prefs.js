// 언어와 테마 선택을 읽어 첫 화면을 그리기 전에 적용한다. 깜빡임을 막기 위해 head에서 바로 실행한다.
"use strict";

const prefs = (() => {
  const LANGS = ["ko", "ja", "en"];
  const root = document.documentElement;
  const system = matchMedia("(prefers-color-scheme: dark)");

  // 저장소를 쓸 수 없는 브라우저 설정에서도 화면은 동작해야 한다.
  const read = (key) => { try { return localStorage.getItem(`ghcm.${key}`); } catch { return null; } };
  const write = (key, value) => { try { localStorage.setItem(`ghcm.${key}`, value); } catch { /* 이번 접속에만 적용된다 */ } };

  // 고른 적이 없으면 브라우저 언어 중 지원하는 첫 언어를 쓴다.
  const detect = () => (navigator.languages || []).map((l) => l.slice(0, 2).toLowerCase()).find((l) => LANGS.includes(l)) || "en";
  const applyLang = (lang) => { root.lang = lang; };
  const applyTheme = (theme) => { root.dataset.theme = theme; };

  const savedLang = read("lang");
  const savedTheme = read("theme");
  let themeChosen = savedTheme === "light" || savedTheme === "dark";
  applyLang(LANGS.includes(savedLang) ? savedLang : detect());
  applyTheme(themeChosen ? savedTheme : system.matches ? "dark" : "light");

  return {
    langs: LANGS,
    get lang() { return root.lang; },
    get theme() { return root.dataset.theme; },
    setLang(lang) { applyLang(lang); write("lang", lang); },
    setTheme(theme) { themeChosen = true; applyTheme(theme); write("theme", theme); },
    // 직접 고르기 전까지는 운영체제 설정이 바뀌면 따라간다.
    onSystemTheme(callback) {
      system.addEventListener("change", (e) => { if (!themeChosen) { applyTheme(e.matches ? "dark" : "light"); callback(); } });
    },
  };
})();
