# Contributing

Bug reports and pull requests are welcome. The
[rules for all LibreSpeed repositories](https://github.com/librespeed/.github/blob/main/CONTRIBUTING.md)
apply here, and this repository adds these:

- The output of this client is read by scripts and followed by the Rust port.
  Say in the pull request what changes for a user.
- A change that needs something new from the backend is agreed in
  [librespeed/speedtest](https://github.com/librespeed/speedtest) first.
- Run `gofmt -l .`, `go vet ./...` and `go test ./...` before you push.

[AGENTS.md](AGENTS.md) has the full rules, for tools and for the people who
run them.
