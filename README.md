# Baton

One address for every language model your teams use. It sends requests to OpenAI, Anthropic or your own models, keeps every team inside its budget, and **finishes an answer on another provider when the first one dies in the middle of a sentence**. The reader sees a short pause.

![A provider is cut off, and another one finishes the sentence](docs/demo.gif)

The console, with fake providers. Every line is an answer being written. Cutting off a provider makes its answers change lanes. What the second model wrote is underlined in yellow.

Written in Go, with Redis, Prometheus, OpenTelemetry and Grafana.

## Why not just retry?

**Answers that stop halfway.** Fallback is easy as long as nothing has been sent. After 200 words, most gateways can only show an error. Baton asks the next model for the rest, lets it repeat the last few words, and cuts these off again. That shows exactly where the new part begins. [How it works](docs/handover.md)

**Budgets that leak.** The price of an answer is known when it is finished, so a hundred requests at once can all spend the same last dollar. Baton sets aside the most a request can cost before it starts, and gives back what wasn't needed. [How it works](docs/budgets.md)

**Slow providers.** If the first word takes longer than in 95 of the last 100 answers, the next model is asked too, and the faster one wins. Only a small share of requests may do this, so a bad day at one provider doesn't double your bill.

## Does it work?

**With fake providers that break in every way they can:** they refuse, stall, cut the line, send errors in the middle or ignore the request to repeat the last words. A quarter of all calls fail. Of 1,280 answers, 1,257 arrived whole, to the letter. The other 23 ended with a clear error, because all three providers had failed. The gateway's books were 2 to 4% above the providers' bills. This test runs with every change.

**With real models:** Qwen2.5 1.5B answered 40 school maths questions and was cut off at a random place in each answer. Gemma 3 4B finished them.

| | Correct answers |
|---|---:|
| Qwen alone | 20 of 40 |
| Gemma alone | 30 of 40 |
| Qwen, cut off, then Gemma carries on from the last character | 25 of 40 |
| Qwen, cut off, then Gemma is asked to repeat the last words | 23 of 40 |

So changing the model in the middle did no harm here, though 40 questions are too few for small differences. These models are small, and Gemma repeated the last words exactly only 21 times. Even so, a look at all 40 joins found only one where Baton cut in the wrong place: a formula is there twice. In a few others Gemma itself went on a little abruptly. In two answers Gemma only repeated the words and stopped. Baton now notices this and asks the next model. All answers are in [results](results/real_models.jsonl), and [real_models.py](tools/real_models.py) repeats the test.

**Compared with other gateways**, all on the same two processor cores, in front of the same fake provider that streams answers of 40 tokens:

| | Added to the first word | Slowest 1% | Answers per second at the limit |
|---|---:|---:|---:|
| Baton | 1.0 ms | 1.3 ms | 2,807 |
| Bifrost 2.9.2 (Go) | 1.3 ms | 1.8 ms | 1,055 |
| LiteLLM 1.115.0 (Python) | 35 ms | 146 ms | 48 |

Baton checked two budgets and two rate limits in Redis for every request. The other two had no limits to check. Both can do many things that Baton can't. The delay was measured at 20 requests per second, the limit with 100 clients that never pause. All numbers are in [results](results/bench.jsonl), and [run.sh](bench/run.sh) repeats the comparison.

## Try it

You need Docker, but no API key: the providers in the demo are fake.

```
git clone https://github.com/anshumann7773/baton-llm-gateway
cd baton-llm-gateway
docker compose up
```

- [The console](http://localhost:8080/console/#admin=demo&key=baton-demo-search): ask something, then press **Cut off the provider** while the answer is being written.
- [Grafana](http://localhost:3000): requests, handovers, costs and speed of each provider.
- [Jaeger](http://localhost:16686): one request with every call it needed.

![The Grafana dashboard](docs/grafana.png)

## Use it for real

Copy [gateway.yaml](examples/gateway.yaml), put in your providers, prices and teams, and start it:

```yaml
routes:
  smart:                      # clients ask for "smart" as if it were a model
    - {model: anthropic/claude-opus-5-6, price: {input: 4, output: 20, cache_read: 0.2}}
    - {model: openai/gpt-6.2-sol, price: {input: 2, output: 10, cache_read: 0.1}}
teams:
  search:
    budget: 200
    per: month
    requests_per_minute: 600
    keys:
      - {name: backend, sha256: ...}   # made with: baton key
```

Programs keep using the client they have. Only the address changes, and either client reaches every provider:

```python
client = openai.OpenAI(base_url="http://localhost:8080/v1", api_key="baton-...")
client.chat.completions.create(model="smart", messages=[...], stream=True)

client = anthropic.Anthropic(base_url="http://localhost:8080", api_key="baton-...")
client.messages.create(model="smart", max_tokens=1000, messages=[...])
```

Tools, images, JSON schemas and thinking work too, as far as the provider can do them. Options that only one provider knows are passed on to that provider and left out for the others.

| When | the client gets |
|---|---|
| the budget is used up | 402, with what was needed and what was left |
| there are too many requests or tokens in a minute | 429, with the time to wait |
| no provider can answer | 502, 503 or 504, or an error at the end of the stream if the answer had begun |

## What it can't do

- The second model can't know what the first one was going to write. The sentence fits together, but the plan behind it may change.
- It hasn't run against the paid services of OpenAI and Anthropic yet, because I had no keys for this. It was tested with fake ones that follow their documentation, with their official Python clients, and with real models in Ollama.
- If a provider dies in the middle, its bill can only be guessed. [More on this](docs/budgets.md#where-the-numbers-arent-exact)
- It does chat only: no embeddings, no images as output, and OpenAI's newer Responses API isn't supported.
- There is no cache for repeated questions.

## Inside

```
cmd/baton          the gateway
cmd/fakellm        fake providers that break on demand
internal/chat      one form for requests and answers of both APIs
internal/provider  OpenAI, Anthropic and Ollama
internal/relay     fallback, handover, races, circuit breaker
internal/limits    budgets and rate limits, in Redis or in memory
internal/server    HTTP, keys, console
```

`make test` runs all tests, with the race detector on. Set `REDIS_URL` to test the limits on a real Redis too.

Ideas that came from elsewhere: [LiteLLM](https://docs.litellm.ai/docs/proxy/budget_reservation) also reserves budget but calls it "not a hard ceiling". [API7's AI gateway](https://docs.api7.ai/ai-gateway/routing/mid-stream-fallback) can also continue an answer, though its documentation warns of repeated words. The request to go on follows [Anthropic's advice](https://platform.claude.com/docs/build-with-claude/streaming) for interrupted streams.

I built this project with the help of an AI coding assistant.
