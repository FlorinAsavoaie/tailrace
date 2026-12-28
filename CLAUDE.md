# tailrace

A Go daemon for Tailscale subnet routers on EC2. [README.md](README.md) describes
what it does and how it is set up and operated,
[docs/architecture.md](docs/architecture.md) how it works.

README.md is only for users. Anything about developing tailrace belongs here.

## Commands

```sh
make build   # dist/tailrace-linux-{amd64,arm64}
make rpm     # also dist/tailrace.amzn2023.{x86_64,aarch64}.rpm, in Docker
make test    # go vet, then all tests with the race detector
make clean
```

## Testing

`make test` includes a simulation of three routers failing in various ways, in
`internal/controller/simulation_test.go`. The tests of the AWS parts are skipped
unless there is a fake AWS to run them against:

```sh
docker run --rm -p 5000:5000 motoserver/moto
MOTO_ENDPOINT=http://localhost:5000 make test
```

[test/stack.yaml](test/stack.yaml) is an end-to-end test on real AWS. README.md also
links to it as the complete example of a setup, so keep it fit for that.

## Contributing

`main` only changes by pull requests, which are rebased and need passing
checks. The checks are the jobs of
[ci.yml](.github/workflows/ci.yml), which the ruleset of `main` requires by
name, so rename them in both places, and the results of
[CodeQL](.github/workflows/codeql.yml).

Actions must be pinned to a full commit hash, and only those of GitHub and the
ones listed in the settings under Actions may run.

Never create tags or releases by hand, they can't be changed afterwards. The user
releases with `/release`.

## The package

[deploy/rpm](deploy/rpm) packages the binaries for Amazon Linux 2023.

- Keep the version out of the file names, so that the URL of the latest package
  never changes.
- systemd acts on the exit codes of `tailrace check-config` through
  `ExecCondition=`: 0 starts the service, 1 skips it because nothing is
  configured, 255 fails.

## How the code is organized

| Package | |
|---|---|
| `cmd/tailrace` | puts the parts together; `platform.go` picks the cloud provider |
| `internal/controller` | what a router does and when; defines the interfaces it needs |
| `internal/cluster` | what routers tell each other, and the election rules |
| `internal/cluster/dynamostore` | keeps that in DynamoDB |
| `internal/cloud` | provider-neutral route tables, routes and nodes |
| `internal/cloud/awscloud` | those of AWS, and what the controller's hooks do there |
| `internal/tailnet` | a router's status in the tailnet, and address ranges |
| `internal/tailnet/tailscaled` | talks to the local tailscaled |
| `internal/reach` | pings the other routers |
| `internal/awstest` | connects tests to the fake AWS |
