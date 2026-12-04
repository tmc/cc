# USD price sources

`go generate ./ccusage` builds `prices.json` offline from these pinned extracts.
Each TSV starts with the official pricing URL, followed by the provider, first
applicable UTC date and retrieval UTC date. When the provider gives no effective
date, the extract begins on the retrieval date. Keep past extracts when adding
prices so a new rate cannot reprice an older request.

The cells preserve the provider's USD prices per million tokens. The header
names the token categories in the source's column order. Commas in the model
column separate exact API IDs for the same row. Context tiers are ordered by
their inclusive maximum prompt size, counting cache reads and writes. A dash in
that column means no upper limit. A missing price or a dash in a price column
leaves that category unpriced.

To refresh, fetch the URL in the first line and extract the standard list-price
rows below. Keep the model ID, bounds and rates together. Record the dates in a
new TSV, then run the generator and `go test ./ccusage`.

- Anthropic's May 27, 2026 list uses the four Claude API rows marked Standard,
  Global and All. The source PDF has SHA-256
  `dc372a994199f77b1e140e775875fd610591c69f31aa8e7ff8394908647b71ad`.
- Anthropic's December table uses the active models in the “Model pricing”
  section, including both Haiku 5.5 prompt-length tiers. Model IDs and aliases
  come from the Claude API rows of the [model catalog](https://platform.claude.com/docs/en/models/overview).
- OpenAI's October 2024 prompt caching price announcement names two GPT-4o
  snapshot IDs. Its December 2025 GPT-5.2 announcement gives the API pricing
  for GPT-5.2 and its chat alias.
- OpenAI's December 2026 “Standard pricing data” tables provide text rates.
  The specialized models table adds GPT-5.3-Codex. The 30-minute and 12-hour
  write columns do not match a duration reported by ccusage. GPT-5.4,
  GPT-5.5 and their Pro models specify session-wide long-context pricing on
  their model pages. The extract omits those four models.
- Google's December table uses the Gemini 4 Carbon, Neon, Hydrogen and Argon
  Standard paid-tier rows for input, output (including thinking) and implicit
  cache reads.
