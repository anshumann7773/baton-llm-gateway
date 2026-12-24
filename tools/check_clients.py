"""Talks to a running demo gateway with the official clients of OpenAI and
Anthropic, because what they accept is what counts.

    pip install openai anthropic
    python tools/check_clients.py
"""

import json

import anthropic
import openai

URL, KEY = "http://localhost:8080", "baton-demo-search"
QUESTION = [{"role": "user", "content": "How does a relay race work?"}]
TOOL_QUESTION = [{"role": "user", "content": "Use the tool"}]
SCHEMA = {"type": "object", "properties": {"question": {"type": "string"}}}


def check_openai():
    client = openai.OpenAI(base_url=URL + "/v1", api_key=KEY)
    whole = client.chat.completions.create(model="smart", messages=QUESTION)
    text = whole.choices[0].message.content
    assert whole.choices[0].finish_reason == "stop" and whole.usage.completion_tokens > 0

    pieces, usage = "", None
    options = {"include_usage": True}
    for chunk in client.chat.completions.create(model="smart", messages=QUESTION, stream=True, stream_options=options):
        usage = chunk.usage or usage
        for choice in chunk.choices:
            pieces += choice.delta.content or ""
    assert pieces == text and usage.completion_tokens > 0

    tools = [{"type": "function", "function": {"name": "search", "parameters": SCHEMA}}]
    with client.chat.completions.stream(model="smart", messages=TOOL_QUESTION, tools=tools) as stream:
        call = stream.get_final_completion().choices[0].message.tool_calls[0]
    assert call.function.name == "search" and json.loads(call.function.arguments)["question"] == "Use the tool"

    # The result of the tool goes back, and another provider has to understand it.
    follow_up = TOOL_QUESTION + [
        {"role": "assistant", "tool_calls": [call.model_dump(include={"id", "type", "function"})]},
        {"role": "tool", "tool_call_id": call.id, "content": "42"},
    ]
    assert client.chat.completions.create(model="fast", messages=follow_up).choices[0].message.content
    assert {m.id for m in client.models.list()} == {"smart", "fast"}


def check_anthropic():
    client = anthropic.Anthropic(base_url=URL, api_key=KEY)
    whole = client.messages.create(model="smart", max_tokens=500, messages=QUESTION)
    assert whole.stop_reason == "end_turn" and whole.usage.output_tokens > 0

    with client.messages.stream(model="smart", max_tokens=500, messages=QUESTION) as stream:
        pieces = "".join(stream.text_stream)
        final = stream.get_final_message()
    assert pieces == final.content[0].text == whole.content[0].text
    assert final.usage.input_tokens == whole.usage.input_tokens

    tools = [{"name": "search", "input_schema": SCHEMA}]
    with client.messages.stream(model="smart", max_tokens=500, messages=TOOL_QUESTION, tools=tools) as stream:
        final = stream.get_final_message()
    assert final.stop_reason == "tool_use" and final.content[0].input == {"question": "Use the tool"}


def check_errors():
    client = openai.OpenAI(base_url=URL + "/v1", api_key="baton-demo-support", max_retries=0)
    try:
        client.chat.completions.create(model="smart", messages=QUESTION, max_tokens=8000, extra_body={"n": 1})
        client.chat.completions.create(model="smart", messages=[{"role": "user", "content": "x" * 100_000}], max_tokens=8000)
        raise AssertionError("the budget of the support team allows this?")
    except openai.APIStatusError as error:
        assert error.status_code == 402 and error.code == "budget_exceeded", error
    try:
        anthropic.Anthropic(base_url=URL, api_key="wrong").messages.create(model="smart", max_tokens=1, messages=QUESTION)
        raise AssertionError("a wrong key was accepted")
    except anthropic.AuthenticationError:
        pass


check_openai()
check_anthropic()
check_errors()
print("Both clients are happy.")
