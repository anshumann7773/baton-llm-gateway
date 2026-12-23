// The console. It shows the news of the gateway as runners on a track: each
// line is an answer being written, and it changes lanes when another provider
// takes over.

const $ = (id) => document.getElementById(id);
const WINDOW = 30_000; // milliseconds shown on the track
const LANE = 62; // height of a lane, as in style.css
const ROWS = 7; // answers side by side in one lane

// A link such as /console/#admin=demo&key=baton-demo-search fills in the keys.
const link = new URLSearchParams(location.hash.slice(1));
let admin = link.get("admin") ?? sessionStorage.getItem("admin") ?? "";
$("key").value = link.get("key") ?? "";
history.replaceState(null, "", location.pathname);

const lanes = new Map(); // target -> number of its lane
const requests = new Map(); // id -> {team, route, began, legs}
let legs = []; // those that are still on the track, oldest first

const call = (path, options = {}) =>
  fetch(path, { ...options, headers: { Authorization: `Bearer ${admin}` } });

const element = (tag, properties = {}, ...children) => {
  const made = Object.assign(document.createElement(tag), properties);
  made.append(...children);
  return made;
};

const dollars = (n) => (n >= 0.01 || n === 0 ? `$${n.toFixed(2)}` : `$${n.toFixed(5)}`);
const seconds = (ms) => `${(ms / 1000).toFixed(ms < 10_000 ? 2 : 1)} s`;
const providerOf = (target) => target.split("/")[0];
const modelOf = (target) => target.slice(target.indexOf("/") + 1);

// ---- The start

async function open() {
  const response = await call("/admin/state").catch(() => null);
  $("login").hidden = Boolean(response?.ok);
  $("console").hidden = !response?.ok;
  if (!response?.ok) {
    if (admin) $("login-problem").textContent = response ? "This isn't the admin key." : "The gateway can't be reached.";
    return;
  }
  sessionStorage.setItem("admin", admin);
  const state = await response.json();
  drawLanes(state);
  show(state);
  $("route").replaceChildren(...Object.keys(state.routes).sort().reverse().map((name) => element("option", {}, name)));
  setInterval(refresh, 1000);
  requestAnimationFrame(draw);
  follow();
}

$("login").addEventListener("submit", (event) => {
  event.preventDefault();
  admin = $("admin").value;
  open();
});

async function refresh() {
  const response = await call("/admin/state").catch(() => null);
  if (response?.ok) show(await response.json());
  else $("summary").textContent = "The gateway can't be reached. Trying again.";
}

// ---- News

async function follow() {
  for (;;) {
    try {
      const response = await call("/admin/news");
      for await (const data of events(response.body)) hear(JSON.parse(data));
    } catch {
      // The connection broke. The next one is a second away.
    }
    await new Promise((wake) => setTimeout(wake, 1000));
  }
}

// events yields the data of a stream of server-sent events, and its comments
// if asked to.
async function* events(body, comments = false) {
  const reader = body.pipeThrough(new TextDecoderStream()).getReader();
  let rest = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    const lines = (rest + value).split("\n");
    rest = lines.pop();
    for (const line of lines) {
      if (line.startsWith("data: ")) yield line.slice(6);
      else if (comments && line.startsWith(":")) yield line;
    }
  }
}

function hear(news) {
  const now = performance.now();
  if (news.kind === "began") {
    requests.set(news.request, { ...news, began: now, legs: [] });
    return;
  }
  if (news.kind === "refused") {
    log({ ...news, legs: [] }, news.error, now);
    return;
  }
  const request = requests.get(news.request);
  if (!request) return; // it began before the console was opened
  if (news.kind === "started") {
    const before = request.legs.findLast((leg) => !news.hedge || !leg.ended);
    const leg = { target: news.target, began: now, hedge: news.hedge, continues: news.continues, before, row: freeRow(news.target) };
    request.legs.push(leg);
    legs.push(leg);
    return;
  }
  if (news.kind === "done") {
    requests.delete(news.request);
    log({ ...request, ...news, took: now - request.began }, news.error, now);
    return;
  }
  const leg = request.legs.findLast((l) => l.target === news.target && !l.ended);
  if (news.kind === "spoke" && leg) leg.spoke = now;
  if (news.kind === "answers" && leg) leg.answers = true;
  if (news.kind === "ended" && leg) Object.assign(leg, { ended: now, error: news.error });
}

function freeRow(target) {
  const used = new Set(legs.filter((l) => l.target === target && !(l.ended < performance.now() - 1500)).map((l) => l.row));
  for (let row = 0; row < ROWS; row++) if (!used.has(row)) return row;
  return Math.floor(Math.random() * ROWS);
}

// ---- The track

function drawLanes(state) {
  const providers = Map.groupBy(state.targets, (t) => providerOf(t.name));
  $("lanes").replaceChildren(...[...providers].map(([name, targets]) => {
    const button = element("button", { type: "button" });
    button.addEventListener("click", () => drill(name, !box.classList.contains("down")));
    const box = element("div", { className: "provider" },
      element("div", { className: "names" }, element("strong", {}, name), element("span", { className: "state" }), button),
      element("div", {}, ...targets.map((t) => {
        lanes.set(t.name, lanes.size);
        return element("div", { className: "lane" }, modelOf(t.name));
      })));
    box.dataset.name = name;
    return box;
  }));
}

async function drill(provider, down) {
  await call(`/admin/drills/${provider}`, { method: down ? "PUT" : "DELETE" });
  await refresh();
}

function show(state) {
  for (const box of $("lanes").children) {
    const down = state.drills[box.dataset.name];
    const targets = state.targets.filter((t) => providerOf(t.name) === box.dataset.name);
    const resting = targets.filter((t) => t.resting);
    box.classList.toggle("down", down);
    box.querySelector("button").textContent = down ? "Bring back" : "Cut off";
    box.querySelector(".state").textContent = down ? "Cut off by you"
      : resting.length ? `${resting.length === targets.length ? "Resting" : `${resting.map((t) => modelOf(t.name)).join(", ")} resting`} after errors`
      : "In use";
  }
  const running = [...requests.values()].length;
  $("summary").textContent = `${running} ${running === 1 ? "answer" : "answers"} being written`;
  $("teams").replaceChildren(...state.teams.map((team) => {
    const part = (amount) => `${Math.min(100, (100 * amount) / (team.budget || Infinity))}%`;
    const spent = element("i", { className: "spent" });
    const held = element("i", { className: "held" });
    spent.style.width = part(team.spent);
    held.style.width = part(team.held);
    const period = { day: " today", month: " this month", forever: "" }[team.per] ?? "";
    return element("li", {},
      element("div", { className: "amounts" }, element("strong", {}, team.scope),
        element("span", {}, team.budget ? `${dollars(team.spent)} of ${dollars(team.budget)}${period}` : `${dollars(team.spent)}, no limit`)),
      element("div", { className: "bar" }, spent, held));
  }));
}

const calm = matchMedia("(prefers-reduced-motion: reduce)");
let drawnAt = 0;

function draw(time) {
  requestAnimationFrame(draw);
  if (calm.matches && time - drawnAt < 1000) return;
  drawnAt = time;
  const canvas = $("field");
  const width = canvas.clientWidth;
  const height = $("lanes").clientHeight;
  const scale = devicePixelRatio;
  if (canvas.width !== Math.round(width * scale) || canvas.height !== Math.round(height * scale)) {
    canvas.width = width * scale;
    canvas.height = height * scale;
    canvas.style.height = `${height}px`;
  }
  const c = canvas.getContext("2d");
  c.setTransform(scale, 0, 0, scale, 0, 0);
  c.clearRect(0, 0, width, height);

  const now = performance.now();
  legs = legs.filter((leg) => !(leg.ended < now - WINDOW));
  const right = width - 22;
  const x = (t) => right - ((now - t) / WINDOW) * right;
  const tops = [...document.querySelectorAll(".lane")].map((lane) => lane.offsetTop + lane.offsetParent.offsetTop);
  const y = (leg) => tops[lanes.get(leg.target)] + 25 + (leg.row / (ROWS - 1)) * (LANE - 33);

  c.lineCap = "round";
  for (const leg of legs) {
    const end = leg.ended ?? now;
    const level = y(leg);
    const taken = leg.continues || leg.before?.taken;
    leg.taken = taken;
    c.strokeStyle = taken ? "#ffd43b" : "#fff";
    const line = (from, to, thick, dash) => {
      c.lineWidth = thick;
      c.setLineDash(dash);
      c.beginPath();
      c.moveTo(from, level);
      c.lineTo(to, level);
      c.stroke();
    };
    line(x(leg.began), x(leg.spoke ?? end), 1.5, [1, 4]);
    if (leg.spoke) line(x(leg.spoke), x(end), 2.5, []);
    if (leg.before && !leg.hedge) { // the baton changes hands
      const from = [x(leg.before.ended ?? leg.began), y(leg.before)];
      const to = [x(leg.began), level];
      c.lineWidth = 1.5;
      c.setLineDash([]);
      c.beginPath();
      c.moveTo(...from);
      c.bezierCurveTo(from[0] + 12, from[1], to[0] - 12, to[1], ...to);
      c.stroke();
    }
    if (leg.error && !leg.error.startsWith("cancelled")) {
      const at = x(end);
      c.strokeStyle = "#fff";
      c.lineWidth = 2;
      c.setLineDash([]);
      c.beginPath();
      c.moveTo(at - 3.5, level - 3.5);
      c.lineTo(at + 3.5, level + 3.5);
      c.moveTo(at + 3.5, level - 3.5);
      c.lineTo(at - 3.5, level + 3.5);
      c.stroke();
    } else if (!leg.ended && leg.spoke) {
      c.fillStyle = taken ? "#ffd43b" : "#fff";
      c.beginPath();
      c.arc(x(now), level, 3.5, 0, 7);
      c.fill();
    }
  }
}

// ---- The table

function log(request, error) {
  const path = element("td");
  request.legs.filter((leg) => leg.answers).forEach((leg, i) => {
    if (i > 0) path.append(", then ");
    path.append(element(leg.continues ? "mark" : "span", {}, leg.target));
  });
  const result = error ? error.replace(/^\w+( \(HTTP \d+\))?: /, "")
    : request.handovers ? `Complete, after ${request.handovers === 1 ? "a handover" : `${request.handovers} handovers`}`
    : "Complete";
  const number = (text) => element("td", { className: "number" }, text);
  const tokens = (request.input ?? 0) + (request.output ?? 0);
  $("log").prepend(element("tr", {},
    element("td", {}, request.team), element("td", {}, request.route), path,
    number(tokens ? tokens.toLocaleString("en") : ""), number(request.cost === undefined ? "" : dollars(request.cost)),
    number(request.took ? seconds(request.took) : ""),
    element("td", { className: error ? "bad" : "" }, result)));
  while ($("log").children.length > 14) $("log").lastChild.remove();
}

// ---- Asking a question

let speaking = null; // the provider that is writing the answer right now

$("cut").addEventListener("click", () => speaking && drill(speaking, true));

$("question-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  $("answer").replaceChildren();
  $("writers").replaceChildren();
  const complain = (text) => $("answer").append(element("span", { className: "problem" }, text));
  let part = null;
  try {
    const response = await fetch("/v1/chat/completions", {
      method: "POST",
      headers: { Authorization: `Bearer ${$("key").value}`, "X-Baton-Trace": "1" },
      body: JSON.stringify({ model: $("route").value, stream: true, messages: [{ role: "user", content: $("question").value }] }),
    });
    if (!response.ok) {
      complain(capital((await response.json()).error.message));
      return;
    }
    for await (const data of events(response.body, true)) {
      if (data.startsWith(": baton ")) {
        const { target, continues } = JSON.parse(data.slice(8));
        speaking = providerOf(target);
        $("cut").disabled = false;
        $("cut").textContent = `Cut off ${speaking}`;
        part = element("span");
        $("answer").append(part);
        $("writers").append(element("li", {}, continues ? `${target} took over` : `${target} began`));
      } else if (data.startsWith("{")) {
        const chunk = JSON.parse(data);
        if (chunk.error) complain(` ${capital(chunk.error.message)}`);
        else part?.append(chunk.choices[0]?.delta?.content ?? "");
      }
    }
  } catch {
    complain(" The connection to the gateway broke.");
  } finally {
    speaking = null;
    $("cut").disabled = true;
    $("cut").textContent = "Cut off the provider";
  }
});

const capital = (text) => `${text[0].toUpperCase()}${text.slice(1)}.`;

open();
