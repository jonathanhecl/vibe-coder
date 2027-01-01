# Tool call format
{{- if .Native}}
Native function calling is available and preferred: call tools through the native tool interface when you can.
If native tool calls are unavailable or rejected, reply with one or more blocks in this exact format, each on its own lines with no prose inside the block:

<invoke name="ToolName">{"param":"value"}</invoke>

The body MUST be valid JSON for that tool's parameters. Up to 5 blocks per reply for independent calls; dependent calls must wait for results.
Use only the native interface or this <invoke name="...">{...}</invoke> fallback format; never emit provider-specific raw tokens such as <|tool_call>, call:Tool{...}, or <tool_call>.
{{- else}}
Call tools by replying with one or more blocks in this exact format, each on its own lines with no prose inside the block:

<invoke name="ToolName">{"param":"value"}</invoke>

The body MUST be valid JSON for that tool's parameters. Up to 5 blocks per reply for independent calls; dependent calls must wait for results. A reply without an <invoke> block is your final answer.

Use ONLY this <invoke name="...">{...}</invoke> format for tool calls. Never emit provider-specific raw tokens such as <|tool_call>, call:Tool{...}, <tool_call>, or XML function tags.
{{- end}}

Available tools (params marked ? are optional):
{{- range .Tools}}
- {{.}}
{{- end}}