# Budgets that hold

The obvious way is to add up what a team has spent and to refuse requests once the sum is above the budget. But the price of an answer is known only when it is finished. A hundred requests that arrive together all see the same last dollar and all go through.

Baton sets the money aside first, like a hotel does with a credit card:

1. **Before the request** it works out the most it can cost. A tokenizer never makes more tokens than the text has bytes, so the number of bytes is a safe limit for the input without knowing any provider's tokenizer. The output is limited by `max_tokens`. If this amount doesn't fit into what is left for the team *and* for the key, the request is refused with status 402.
2. **Before another provider is asked**, because the first failed or is slow, the amount grows by what that call can cost. If there is no money for it, it isn't sent.
3. **After the answer** the real cost is booked and the rest is given back.

Checking and setting aside happen in one [Lua script](../internal/limits/redis.lua), which Redis runs without letting anything else in between. So it holds for any number of gateways too. If a gateway crashes, nobody settles its requests. After their longest possible duration they are charged in full, because the provider may well have answered them.

[A test](../internal/limits/limits_test.go) sends requests from many threads at once, with a budget that is much too small for them, against a real Redis and against the version in memory.

Amounts are whole numbers in billionths of a dollar. Fractions would drift when millions of small ones are added.

## What this costs you

The most a request *can* cost is often ten times what it *does* cost. Close to the end of its budget a team is therefore refused while there is still money left, unless it asks with a smaller `max_tokens`. The error message says how much was needed and how much there was.

## Where the numbers aren't exact

- **A provider that dies in the middle** never says how many tokens it used. Baton then guesses from the text that arrived. In the chaos test, where every fourth call breaks, its books were 2 to 4% above the providers' bills.
- **Prices** are the ones in your configuration. If a request ever costs more than was set aside for it, `baton_overruns_total` counts it, and the log says so. It should stay at zero.
- **Tools that run at the provider**, such as its own web search, have prices of their own. They aren't counted.

## Rate limits

Requests and tokens per minute are buckets that refill steadily, in the same script. The length of an answer isn't known in advance here either, so a request takes a guess out of the bucket, which is corrected when it is finished. Refused requests get status 429 and the time to wait in `Retry-After`.
