# How an answer changes hands

A model writes an answer piece by piece. If its provider fails after 200 words, a usual fallback has two bad choices: start over, so that the reader sees the text twice or a different one, or give up. Most gateways give up, because fallback is easy only as long as nothing has been sent.

Baton asks the next model for the *rest* of the answer. The client sees one stream that pauses for a moment and goes on.

## Finding the place to go on

There are two kinds of models.

**Some continue a begun answer.** The unfinished text is sent as the last message, and the model carries on from its last character. Ollama does this if the model's template allows it, which those in Ollama's library mostly do. In the configuration this is `prefill: true`, the default for Ollama.

**Others always begin a new message.** OpenAI's models do, and Claude does since version 4.6. They have to be told in words. But a model that is told "continue" can begin with a space or without one, repeat half a sentence or skip a word, and nothing in its answer shows which. So Baton asks for something it can check:

> The last words of your answer were: *(up to 60 bytes)*
>
> Then it was cut off by a technical fault. Write these last words again, exactly as they are above, and go straight on with the rest of your answer.

Baton knows these last words. It holds the new text back until they have gone by, cuts them off and passes on what follows. That gives the exact place, down to the space between two words. It also repairs a word that was cut in half: after "the reve" the model writes "the revenue", and "nue" is passed on.

## When the model doesn't do as asked

Large models follow this request well, small ones often don't. Trying it with real ones showed what goes wrong, and the seam deals with each case:

| The model | Baton |
|---|---|
| changes spaces or the marks for bold text | compares the letters only |
| repeats fewer words, or a whole sentence more | looks for the longest end that both texts share |
| leaves something out while repeating | cuts off as far as it followed, and finds where it took up the end again |
| doesn't repeat anything and just goes on | adds a space if one is missing |
| repeats the words and stops there | asks the next model, if the text clearly ends in the middle of a sentence |

A few letters can match by accident. So short matches count only at the very start, and only if they are whole words.

All of this is in [seam.go](../internal/relay/seam.go).

## What can't be cut in two

- **Tool calls** are passed on only when they are whole. If the provider dies halfway through one, the client hasn't seen any of it, and the next model simply makes the call. If a whole call has already gone out, the answer ends there as if the model had stopped: a second model would make its own calls on top.
- **Thinking** isn't passed from one provider to another. Its signature is only valid where it was made.
- **JSON with a schema** has no room for a seam that is almost right. Only a model that carries on from the exact character may take over. Without one, the client gets an error.
- **A refusal** by a provider's safety filter is an answer. It is passed on and never tried elsewhere.
- **A bad request** (HTTP 400) would be bad everywhere, so it isn't sent again. The exceptions: it was too long for this model, or another provider had accepted it already.

The length limit counts for the whole answer: the second model gets only the tokens the first one left.

## Slow instead of dead

A provider that takes longer for its first word than in 95 of its last 100 answers gets a rival: the next model is asked as well, the first to speak wins and the other one is cancelled. Because a cancelled call can cost money, only a small share of the requests may be raced (`hedge: 0.02` is 2%), and the money for the second call is set aside first.

A provider that fails half of its latest calls, or says how long to stay away, gets a rest. Then a single request tries it again.
