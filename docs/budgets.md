# Budgets that hold

The obvious way is to add up what a team has spent and to refuse requests once the sum is above the budget. But the price of an answer is known only when it is finished. A hundred requests that arrive together all see the same last dollar and all go through.

Baton sets the money aside first, like a hotel does with a credit card:

1. **Before the request** it works out the most it can cost. A tokenizer never makes more tokens than the text has bytes, so the number of bytes is a safe limit for the input without knowing any provider's tokenizer. The output is limited by `max_tokens`. If this amount doesn't fit into what is left for the team *and* for the key, the request is refused with status 402.
2. **Before another provider is asked**, because the first failed or is slow, the amount grows by what that call can cost. If there is no money for it, it isn't sent.
3. **After the answer** the real cost is booked and the rest is given back.

Checking and setting aside happen in one [Lua script](../internal/limits/redis.lua), which Redis runs without letting anything else in between. So it holds for any number of gateways too. If a gateway crashes, nobody settles its requests. After their longest possible duration they are charged in full, because the provider may well have answered them.

[A test](../internal/limits/limits_test.go) sends requests from many threads at once, with a budget that is much too small for them, against a real Redis and against the version in memory.

Amounts are whole numbers in billionths of a dollar. Fractions would drift when millions of small ones are added.

## What could get around it

A limit on tokens is not yet a limit on money. The price lists have a few surprises:

- **Long requests** cost more per token at some models, five times as much at Claude Haiku 5.5. `long` in the configuration has these prices, and a request that could be long is held at them.
- **Images** cost up to 36,000 tokens at OpenAI and about 4,800 at Anthropic. Nobody downloads them first to look, so this much is set aside for each. For a model that needs more or less, set `image_tokens`.
- **Writing to a cache** costs more than plain input, and OpenAI does it without being asked. So the higher price is always assumed.
- **Faster or local processing** (`service_tier`, `speed`, `inference_geo`) can cost several times as much. The client chooses it, so Baton refuses the values that raise the price, with status 400.
- **Fields Baton doesn't know** are passed on, and might add to the prompt. Their bytes are counted too.

## What this costs you

The most a request *can* cost is often ten times what it *does* cost. Close to the end of its budget a team is therefore refused while there is still money left, unless it asks with a smaller `max_tokens`. The error message says how much was needed and how much there was.

## Where the numbers aren't exact

- **A provider that dies in the middle** never says how many tokens it used. Baton then guesses from the text that arrived. In the chaos test, where every fourth call breaks, its books were 2 to 4% above the providers' bills.
- **Prices** are the ones in your configuration. If a request ever costs more than was set aside for it, `baton_overruns_total` counts it, and the log says so. It should stay at zero.
- **Tools that run at the provider**, such as its own web search, have prices of their own, which aren't counted. They also add text to the prompt that nobody knows beforehand, so such a request can cost more than was set aside.
- **Settings in your account at the provider**, such as a faster service tier for a whole project, are invisible from here. Put the prices you really pay into the configuration.

## Rate limits

Requests and tokens per minute are buckets that refill steadily, in the same script. The length of an answer isn't known in advance here either, so a request takes a guess out of the bucket, which is corrected when it is finished. Refused requests get status 429 and the time to wait in `Retry-After`.
