# tailrace

A Go daemon for Tailscale subnet routers on EC2. [README.md](README.md) describes
what it does and how it is set up and operated,
[docs/architecture.md](docs/architecture.md) how it works.

README.md is only for users. Anything about developing tailrace belongs here.

## Commands

```sh
make build   # dist/tailrace-linux-{amd64,arm64}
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

[test/stack.yaml](test/stack.yaml) is the real thing: a VPC with three routers
and a server behind each. Empty its bucket before deleting it. README.md also
links to it as the complete example of a setup.

## How the code is organized

| Package | |
|---|---|
| `cmd/tailrace` | puts the parts together; `platform.go` picks the cloud provider |
| `internal/config` | environment variables |
| `internal/controller` | what a router does and when; defines the interfaces it needs |
| `internal/cluster` | what routers tell each other, and the election rules |
| `internal/cluster/dynamostore` | keeps that in DynamoDB |
| `internal/cidr` | include and exclude lists |
| `internal/cloud` | provider-neutral route tables, routes and nodes |
| `internal/cloud/awscloud` | those of AWS |
| `internal/tailnet` | a router's status in the tailnet, and address ranges |
| `internal/tailnet/tailscaled` | talks to the local tailscaled |
| `internal/reach` | pings the other routers |
| `internal/awstest` | connects tests to the fake AWS |
