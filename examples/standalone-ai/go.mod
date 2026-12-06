module example.com/standalone-ai

go 1.27

require (
	fletch.page/aikit v0.2.0
	fletch.page/aikit/agent v0.2.0
	fletch.page/aikit/mcp v0.2.0
	fletch.page/aikit/openai v0.2.0
)

require (
	fletch.page/audit v0.5.0 // indirect
	fletch.page/cli v0.5.0 // indirect
	fletch.page/pubsub v0.5.0 // indirect
	fletch.page/quiver v0.5.0 // indirect
)

replace fletch.page/aikit => ../..

replace fletch.page/aikit/agent => ../../agent

replace fletch.page/aikit/mcp => ../../mcp

replace fletch.page/aikit/openai => ../../openai
