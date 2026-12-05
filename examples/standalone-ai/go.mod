module example.com/standalone-ai

go 1.27

require (
	github.com/fletchhq/aikit v0.1.0
	github.com/fletchhq/aikit/agent v0.1.0
	github.com/fletchhq/aikit/mcp v0.1.0
	github.com/fletchhq/aikit/openai v0.1.0
)

require (
	github.com/fletchhq/fletch/audit v0.3.0 // indirect
	github.com/fletchhq/fletch/cli v0.3.0 // indirect
	github.com/fletchhq/fletch/pubsub v0.3.0 // indirect
	github.com/fletchhq/fletch/quiver v0.3.0 // indirect
)

replace github.com/fletchhq/aikit => ../..

replace github.com/fletchhq/aikit/agent => ../../agent

replace github.com/fletchhq/aikit/mcp => ../../mcp

replace github.com/fletchhq/aikit/openai => ../../openai
