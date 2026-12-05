module example.com/standalone-ai

go 1.27

require (
	github.com/fletchhq/aikit v0.0.0-20261205122012-8368264c0466
	github.com/fletchhq/aikit/agent v0.0.0-20261205122012-8368264c0466
	github.com/fletchhq/aikit/mcp v0.0.0-20261205122012-8368264c0466
	github.com/fletchhq/aikit/openai v0.0.0-20261205122012-8368264c0466
)

require (
	github.com/fletchhq/fletch/audit v0.2.1-0.20261205120111-56d7f8f6b13b // indirect
	github.com/fletchhq/fletch/cli v0.2.1-0.20261205120111-56d7f8f6b13b // indirect
	github.com/fletchhq/fletch/pubsub v0.2.1-0.20261205120111-56d7f8f6b13b // indirect
	github.com/fletchhq/fletch/quiver v0.2.1-0.20261205120111-56d7f8f6b13b // indirect
)

replace github.com/fletchhq/aikit => ../..

replace github.com/fletchhq/aikit/agent => ../../agent

replace github.com/fletchhq/aikit/mcp => ../../mcp

replace github.com/fletchhq/aikit/openai => ../../openai
