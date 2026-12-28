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

[test/stack.yaml](test/stack.yaml) is the real thing: a VPC with an Auto
Scaling group of three routers and a server in each zone. The routers wait for
`tailrace.amzn2023.aarch64.rpm` in its bucket. Empty that before
deleting the stack. README.md also links to it as the complete example of a setup.

## Contributing and releasing

`main` only changes by pull requests, which are rebased and need passing
checks. The checks are the jobs of
[ci.yml](.github/workflows/ci.yml), which the ruleset of `main` requires by
name, so rename them in both places, and the results of
[CodeQL](.github/workflows/codeql.yml).

Actions must be pinned to a full commit hash, and only those of GitHub and the
ones listed in the settings under Actions may run.

To release what is on `main`:

```sh
gh workflow run release.yml --ref main -f version=v1.2.3
```

[release.yml](.github/workflows/release.yml) builds it, and then creates the release
together with its tag. Don't create either by hand: releases are immutable, so
nothing can be added to one that is published. Neither tags nor releases can be
changed afterwards, so fix a bad one with a new version. A version with a hyphen,
such as `v1.2.3-rc.1`, becomes a prerelease.

## The package

[deploy/rpm](deploy/rpm) packages the binaries for Amazon Linux 2023, and the build
fails if the result can't be installed there together with Tailscale. The file
names have no version, so that the URL of the latest one never changes.

The service is enabled on installation, but `tailrace check-config` makes systemd
skip it as long as nothing is configured. Its exit codes are those that
`ExecCondition=` expects. An existing `/etc/default/tailrace`, such as from
cloud-init, is kept.

## The package repository

[repository.yml](.github/workflows/repository.yml) publishes dnf repositories on
GitHub Pages, one with the releases and one with the prereleases. They contain only
metadata, which refers to the packages on GitHub. Each run builds them anew from all
releases. The release workflow starts it, and so does whatever people do to releases,
such as deleting one. To start it by hand:

```sh
gh workflow run repository.yml --ref main
```

The settings under Pages need GitHub Actions as the source, and no custom domain.
`rpm.easyhacks.net` is that of the repository `FlorinAsavoaie.github.io`, which makes
GitHub serve the Pages of each other repository below it, these at
<https://rpm.easyhacks.net/tailrace/>. README.md repeats the URL, and so do the
`.repo` files that users have installed, so it shouldn't change.

The domain has to be a CNAME of `florinasavoaie.github.io`, not A records. That also
brings the CAA records that allow GitHub's certificate, which those of
`easyhacks.net` don't.

To support another distribution, build a package for it named
`tailrace.<distribution>.<architecture>.rpm`, and add
`deploy/rpm/repository/<distribution>.repo`.

## Image Builder component

[deploy/cloudformation/image-builder.yaml](deploy/cloudformation/image-builder.yaml)
creates an EC2 Image Builder component that installs a release from GitHub, and a
pipeline per architecture to test it. It needs a release, and a prerelease will do:

```sh
tag=v1.2.3
sum=$(gh release download $tag --pattern SHA256SUMS --output - | shasum -a 256 | cut -d' ' -f1)
aws cloudformation deploy --region us-east-1 --stack-name tailrace-image-builder \
  --template-file deploy/cloudformation/image-builder.yaml --capabilities CAPABILITY_IAM \
  --parameter-overrides ComponentVersion=1.2.3 ReleaseTag=$tag ChecksumsSha256=$sum
```

Then start both pipelines, whose ARNs are outputs of the stack. Delete the AMIs
and snapshots they make when done.

What AWS Marketplace demands, and the template relies on:

- The component must be in us-east-1, and have build version 1. So raise
  `ComponentVersion` with every change to the component, also when tailrace itself
  hasn't changed.
- It replaces the sources of `WebDownload` with copies of its own. They can't
  depend on anything known only during the build.
- It assumes a role to read the component, which `MarketplaceAccess=true` creates.

Old versions of the component are kept when the stack moves on or is deleted.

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
| `internal/cloud/awscloud` | those of AWS, and what the controller's hooks do there |
| `internal/tailnet` | a router's status in the tailnet, and address ranges |
| `internal/tailnet/tailscaled` | talks to the local tailscaled |
| `internal/reach` | pings the other routers |
| `internal/awstest` | connects tests to the fake AWS |
