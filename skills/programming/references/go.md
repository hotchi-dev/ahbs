# Go

1. Locate the module and package. Reuse an existing consumer interface if one is needed. Check whether a zero value means absent or valid, especially for map lookups, and who owns any shared slice backing array.
2. Reproduce the behavior with a table case. Run `go test ./path/to/pkg -run '^TestName$' -count=1 -v` and verify the case ran. With a standalone file, use `go run main.go` and feed the example on stdin.
3. Change the concrete behavior first. Preserve wrapped errors and cancellation. When starting a goroutine, identify who unblocks it on early return and who closes any channel.
4. Format the touched files with gofmt. Test affected importers for a contract change. Exercise concurrent paths under `go test -race` when supported. A race run covers only the paths it executes.
