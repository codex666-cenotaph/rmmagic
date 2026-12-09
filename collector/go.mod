module github.com/codex666-cenotaph/rmmagic/collector

go 1.27.4

require (
	github.com/codex666-cenotaph/rmmagic/shared v0.0.0
	golang.org/x/crypto v0.60.0
)

require golang.org/x/sys v0.50.0 // indirect

replace github.com/codex666-cenotaph/rmmagic/shared => ../shared
