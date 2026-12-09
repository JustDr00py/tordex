package addon

import (
	"html/template"
	"net/http"
)

// configure serves the config page. Opened as /{cfg}/configure (Stremio's
// Configure button) it is prefilled from that config, except the password.
func (s *Server) configure(w http.ResponseWriter, r *http.Request) {
	prefill := Config{}
	if seg := r.PathValue("cfg"); seg != "" {
		if c, err := DecodeConfig(seg); err == nil {
			prefill = c
		}
	}
	prefill.Normalize()
	prefill.Password = ""
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
	err := pageTmpl.Execute(w, map[string]any{
		"PublicURL":    s.PublicURL,
		"NeedPassword": s.Password != "",
		"Prefill":      prefill,
		"Resolutions":  Resolutions,
		"Version":      s.Version,
	})
	if err != nil {
		s.Log.Warn("render config page", "err", err)
	}
}

var pageTmpl = template.Must(template.New("configure").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Tordex: configure</title>
<style>
  :root { color-scheme: light dark; --accent: #6b5bd6; }
  body { font: 15px/1.5 system-ui, sans-serif; max-width: 34rem; margin: 2rem auto; padding: 0 1rem; }
  h1 { margin-bottom: .2rem; } .sub { margin-top: 0; opacity: .7; }
  fieldset { border: 1px solid #8884; border-radius: 8px; margin: 1rem 0; padding: .6rem 1rem 1rem; }
  legend { font-weight: 600; padding: 0 .3rem; }
  label { display: block; margin: .5rem 0 .2rem; }
  .inline label { display: inline-block; margin-right: 1rem; }
  input[type=text], input[type=password], input[type=number], select { width: 100%; box-sizing: border-box; padding: .45rem; border-radius: 6px; border: 1px solid #8886; font: inherit; }
  .hint { font-size: .85em; opacity: .7; margin: .2rem 0 0; }
  .out { display: none; margin-top: 1.2rem; }
  .out input { font-family: ui-monospace, monospace; font-size: .85em; }
  .buttons { display: flex; gap: .5rem; flex-wrap: wrap; margin-top: .6rem; }
  button, a.btn { background: var(--accent); color: #fff; border: 0; border-radius: 6px; padding: .55rem 1rem; font: inherit; cursor: pointer; text-decoration: none; }
  button.secondary { background: #8884; color: inherit; }
  .err { color: #d33; }
</style>
</head>
<body>
<h1>Tordex</h1>
<p class="sub">Build your addon URL. Settings live in the URL; nothing is stored on the server.</p>

<form id="f" onsubmit="return false">
<fieldset>
  <legend>Debrid</legend>
  <label for="d">Service</label>
  <select id="d">
    <option value="none">None: plain torrent streams (use this behind AIOStreams)</option>
    <option value="realdebrid">Real-Debrid</option>
    <option value="torbox">TorBox</option>
    <option value="alldebrid">AllDebrid</option>
    <option value="offcloud">Offcloud</option>
  </select>
  <div id="keyrow">
    <label for="k">API key</label>
    <input id="k" type="password" autocomplete="off">
    <p class="hint">Stored only in your addon URL. Treat that URL like a password.</p>
  </div>
</fieldset>

<fieldset>
  <legend>Filters</legend>
  <label>Resolutions (none ticked = all)</label>
  <div class="inline">{{range .Resolutions}}<label><input type="checkbox" name="r" value="{{.}}"> {{.}}</label>{{end}}</div>
  <label><input type="checkbox" id="cam"> Show CAM / TS / screener releases</label>
  <label for="l">Preferred languages</label>
  <input id="l" type="text" placeholder="e.g. en, fr">
  <p class="hint">Two-letter codes, ranked first. Leave empty for no preference.</p>
</fieldset>

<fieldset>
  <legend>Sorting</legend>
  <label for="s">Sort by</label>
  <select id="s">
    <option value="quality">Quality, then seeders</option>
    <option value="seeders">Seeders</option>
    <option value="size">Size</option>
  </select>
  <label for="n">Maximum streams</label>
  <input id="n" type="number" min="1" max="200">
</fieldset>

{{if .NeedPassword}}
<fieldset>
  <legend>Access</legend>
  <label for="p">Addon password</label>
  <input id="p" type="password" autocomplete="off">
  <p class="hint">This instance requires the password set by its owner.</p>
</fieldset>
{{end}}

<button id="go">Generate install link</button>
<p id="err" class="err"></p>
</form>

<div class="out" id="out">
  <label for="url">Manifest URL (for AIOStreams or manual install)</label>
  <input id="url" type="text" readonly>
  <div class="buttons">
    <a class="btn" id="install" href="#">Install in Stremio</a>
    <button class="secondary" id="copy" type="button">Copy URL</button>
  </div>
</div>

<p class="hint">Tordex {{.Version}}</p>

<script>
const BASE = {{.PublicURL}};
const PREFILL = {{.Prefill}};
const $ = (id) => document.getElementById(id);

function b64url(str) {
  const bytes = new TextEncoder().encode(str);
  let bin = "";
  bytes.forEach((b) => bin += String.fromCharCode(b));
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

function load(c) {
  $("d").value = c.d || "none";
  $("k").value = c.k || "";
  document.querySelectorAll("input[name=r]").forEach((el) => el.checked = (c.r || []).includes(el.value));
  $("cam").checked = !!c.cam;
  $("l").value = (c.l || []).join(", ");
  $("s").value = c.s || "quality";
  $("n").value = c.n || 50;
  toggleKey();
}

function toggleKey() { $("keyrow").style.display = $("d").value === "none" ? "none" : ""; }

function build() {
  const c = {};
  const d = $("d").value;
  if (d !== "none") { c.d = d; c.k = $("k").value.trim(); if (!c.k) throw new Error("Enter your debrid API key."); }
  const r = [...document.querySelectorAll("input[name=r]:checked")].map((el) => el.value);
  if (r.length) c.r = r;
  if ($("cam").checked) c.cam = true;
  const l = $("l").value.split(/[\s,]+/).map((x) => x.trim().toLowerCase()).filter(Boolean);
  if (l.length) c.l = l;
  if ($("s").value !== "quality") c.s = $("s").value;
  const n = parseInt($("n").value, 10);
  if (n && n !== 50) { if (n < 1 || n > 200) throw new Error("Maximum streams must be 1–200."); c.n = n; }
  if ($("p")) { c.p = $("p").value; if (!c.p) throw new Error("Enter the addon password."); }
  return c;
}

$("d").addEventListener("change", toggleKey);
$("go").addEventListener("click", () => {
  $("err").textContent = "";
  try {
    const url = BASE + "/" + b64url(JSON.stringify(build())) + "/manifest.json";
    $("url").value = url;
    $("install").href = url.replace(/^https?:\/\//, "stremio://");
    $("out").style.display = "block";
  } catch (e) { $("err").textContent = e.message; }
});
$("copy").addEventListener("click", () => {
  navigator.clipboard.writeText($("url").value).then(() => $("copy").textContent = "Copied");
});
load(PREFILL);
</script>
</body>
</html>
`))
