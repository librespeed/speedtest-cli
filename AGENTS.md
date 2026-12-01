# AGENTS.md

For coding agents and other automated tools, and for the people who run them.
The same rules apply to changes written by hand.

## What this project is

`librespeed-cli` is the command line client for LibreSpeed servers. Scripts
and other programs read its output, and
[librespeed/speedtest-cli-rust](https://github.com/librespeed/speedtest-cli-rust)
is a port that follows it.

- Options, exit codes, messages and the JSON and CSV formats are a contract. A
  pull request that changes them says so in its description, with what a user
  sees before and after.
- A change that needs something new from the backend, such as a new field in an
  answer, is agreed and merged in
  [librespeed/speedtest](https://github.com/librespeed/speedtest) first.
- Text from a server or a server list is untrusted. New code passes it
  through `output.Sanitize` before it prints it.

## Before you open or update a pull request

```sh
gofmt -l .
go vet ./...
go test ./...
```

`gofmt -l .` prints nothing when the code is formatted. A fix comes with a
test that fails without it.

## Pull requests and comments

- A person reads and approves every push and every comment before it goes out,
  and can explain every line of the change.
- A pull request does one thing. Its description says what changes for a user,
  such as a new CSV column, JSON key or message.
- Push when the change is ready, not after each finding. Do not ask an
  automated reviewer for a new review after every push, and do not change code
  only because one asked. A person decides first whether the finding is right.
- Comment to answer a maintainer or to explain a decision. Post no status
  updates, no repeated summaries of test runs and no mentions of yourself. The
  description and the commits are the record.
- Do not open the same change in several repositories at once. Start where it
  has to land first and wait for it to merge.

Maintainers may close or lock a pull request or an issue that does not follow
this.
