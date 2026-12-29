# Embedded LLM (archive)

[ADR-163](../decisions/163-embedded-llm-removed.md) removed the embedded runtime and its memory planner. This page preserves links from earlier decisions. The full historical spec is available at `b1997079255d:specs/domains/embedded-llm.md`.

For local inference, configure a server you run as an [OpenAI-compatible provider](llm-providers.md). The [configuration load pipeline](configuration.md#load-pipeline) describes how c0wrk handles legacy settings.

## Memory plan

The former planner compared available host and device memory with the estimated launch footprint to select GPU offload and context size.
