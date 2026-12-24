"""Cuts answers of real models off in the middle and lets the gateway finish them.

A model answers school maths questions (GSM8K) in Ollama, greedily. Then the same
answers are given again through the gateway, but the first provider dies at a
random place: it is this script, which plays the recorded answer.
The gateway has to finish the answer with a real model.

The cut comes at the end of one of the pieces that Ollama sent, which can be in
the middle of a word.

  same           the same model carries on from the last character (prefill)
  other, prefill another model carries on from the last character
  other, repeat  another model is asked to repeat the last words and go on, as
                 with providers that don't continue a begun answer

  ollama create first -f ...; ollama create second -f ...
  make build && python3 tools/real_models.py questions.jsonl --first first --second second
"""
import argparse, concurrent.futures, http.server, json, pathlib, random, re, subprocess, tempfile, threading, time, urllib.request

parser = argparse.ArgumentParser()
parser.add_argument("questions", help="GSM8K's test.jsonl")
parser.add_argument("--first", required=True, help="the model that is cut off")
parser.add_argument("--second", required=True, help="the other model")
parser.add_argument("--ollama", default="http://localhost:11434")
parser.add_argument("--count", type=int, default=40)
parser.add_argument("--parallel", type=int, default=4)
parser.add_argument("--out", default="results/real_models.jsonl")
args = parser.parse_args()

PORT = 9100
WAYS = {"same": (args.first, True), "other, prefill": (args.second, True), "other, repeat": (args.second, False)}
cuts, raw, pieces = {}, {}, {}  # by question; raw answers also by way


class Provider(http.server.BaseHTTPRequestHandler):
    """The provider that dies, and a look at what the second one really says."""
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        question = body["messages"][0]["content"]
        self.send_response(200)
        self.send_header("Content-Type", "application/x-ndjson")
        self.end_headers()
        way = urllib.request.unquote(self.path.split("/")[1])
        if way == "dying":
            for piece in cuts[question]:
                line = {"message": {"role": "assistant", "content": piece}, "done": False}
                self.wfile.write(json.dumps(line).encode() + b"\n")
            return  # and the connection ends without an ending
        said = ""
        request = urllib.request.Request(args.ollama + "/api/chat", json.dumps(body).encode())
        with urllib.request.urlopen(request) as answer:
            for line in answer:
                piece = json.loads(line)["message"]["content"]
                said += piece
                if way == "direct" and body["model"] == args.first and piece:
                    pieces.setdefault(question, []).append(piece)
                raw[question, way] = said, body["messages"]
                self.wfile.write(line)

    def log_message(self, *_): pass


def ask(url, model, question):
    body = {"model": model, "temperature": 0, "max_tokens": 600, "stream": False,
            "messages": [{"role": "user", "content": question}]}
    request = urllib.request.Request(url + "/v1/chat/completions", json.dumps(body).encode(),
                                     {"Content-Type": "application/json", "Authorization": "Bearer baton-demo-search"})
    with urllib.request.urlopen(request, timeout=900) as answer:
        choice = json.load(answer)["choices"][0]
        return choice["message"]["content"], choice["finish_reason"]


def result(text):
    numbers = re.findall(r"-?\d[\d,]*(?:\.\d+)?", text)
    return float(numbers[-1].replace(",", "")) if numbers else None


server = http.server.ThreadingHTTPServer(("127.0.0.1", PORT), Provider)
threading.Thread(target=server.serve_forever, daemon=True).start()

free = "price: {input: 0, output: 0}"
providers = "".join(f'  p{i}: {{kind: ollama, url: "http://127.0.0.1:{PORT}/{urllib.request.quote(way)}"}}\n'
                    for i, way in enumerate(["dying", *WAYS]))
# The gateway would soon avoid a provider that always dies. So for each question
# it has a model with a different name.
routes = "".join(f'  "{way} {n}": [{{model: "p0/{n}", {free}}}, '
                 f'{{model: "p{i}/{model}", {free}, prefill: {str(prefill).lower()}}}]\n'
                 for i, (way, (model, prefill)) in enumerate(WAYS.items(), 1) for n in range(args.count))
routes += "".join(f'  "{m}": [{{model: "direct/{m}", {free}}}]\n' for m in (args.first, args.second))
config = tempfile.NamedTemporaryFile("w", suffix=".yaml")
config.write(f"""listen: "127.0.0.1:8090"
timeouts: {{first_word: 10m, silence: 10m, total: 15m}}
providers:
  direct: {{kind: ollama, url: "http://127.0.0.1:{PORT}/direct"}}
{providers}routes:
{routes}teams:
  test:
    keys: [{{name: test, sha256: fe835ecffc03b1b559f17c744338fe1975a176ecd1d7229d576e79a519dd8227}}]
""")
config.flush()

saving = threading.Lock()


def save():
    with saving, open(args.out, "w") as out:
        for row in rows:
            print(json.dumps(row, ensure_ascii=False), file=out)


def fill(name, work):
    """Does the work for every question that doesn't have it yet."""
    print(name, flush=True)
    def one(row):
        if name not in row:
            row[name] = work(row)
            save()
    with concurrent.futures.ThreadPoolExecutor(args.parallel) as pool:
        list(pool.map(one, rows))


gateway = subprocess.Popen(["bin/baton", "-config", config.name], stderr=subprocess.DEVNULL)
time.sleep(1)

try:
    out = pathlib.Path(args.out)
    if out.exists():  # it was interrupted, so go on from there
        rows = [json.loads(line) for line in out.read_text().splitlines()]
    else:
        chosen = random.Random(1).sample(pathlib.Path(args.questions).read_text().splitlines(), args.count)
        rows = [{"number": n, "question": q["question"], "right": float(q["answer"].split("####")[1].replace(",", ""))}
                for n, q in enumerate(map(json.loads, chosen))]

    for model in (args.first, args.second):
        def whole(row):
            text, finish = ask("http://127.0.0.1:8090", model, row["question"])
            answer = {"text": text, "finish": finish, "right": result(text) == row["right"]}
            if model == args.first:
                answer["pieces"] = pieces[row["question"]]
            return answer
        fill(model, whole)

    where = random.Random(2)
    for row in rows:
        all_pieces = row[args.first]["pieces"]
        begun = all_pieces[:where.randint(1, len(all_pieces) - 1)]
        cuts[row["question"]] = begun
        row["cut"] = len("".join(begun))

    for way, (_, prefill) in WAYS.items():
        def rest(row):
            text, finish = ask("http://127.0.0.1:8090", f"{way} {row['number']}", row["question"])
            said, asked = raw[row["question"], way]
            begun = row[args.first]["text"][:row["cut"]]
            assert asked[1]["content"] == begun and text.startswith(begun)
            answer = {"text": text, "finish": finish, "right": result(text) == row["right"],
                      "identical": text == row[args.first]["text"]}
            if not prefill:
                last_words = asked[-1]["content"].split("were:\n\n", 1)[1].split("\n\nThen it was cut off")[0]
                answer |= {"said": said, "last_words": last_words, "repeated": last_words in said}
            return answer
        fill(way, rest)
finally:
    gateway.terminate()

for name in (args.first, args.second, *WAYS):
    line = f"{name:16} right {sum(r[name]['right'] for r in rows):3} of {len(rows)}"
    if name == "same":
        line += f", identical to the uninterrupted answer {sum(r[name]['identical'] for r in rows)}"
    if name == "other, repeat":
        line += f", repeated the last words exactly {sum(r[name]['repeated'] for r in rows)}"
    print(line)
