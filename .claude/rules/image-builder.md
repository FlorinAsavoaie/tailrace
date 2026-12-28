---
paths:
  - "deploy/cloudformation/image-builder.yaml"
---

# Image Builder component

The template creates an EC2 Image Builder component that installs one tailrace
release, and a pipeline per architecture to test it.

## Changing it

- Raise `ComponentVersion` on every deployment that changes the component, also
  when only `ReleaseTag` or the template changed. AWS Marketplace only takes build
  version 1 of a component version.
- Keep the stack in us-east-1, AWS Marketplace demands it.
- AWS Marketplace reads the component with a role that only exists with
  `MarketplaceAccess=true`.
- Old versions of the component are kept on purpose when the stack is updated or
  deleted, because recipes and AWS Marketplace may still use them.
- Images install tailrace from `https://rpm.easyhacks.net/tailrace/` when they are
  built, so that has to work and still have the release.

## Testing it

This creates resources in AWS, so only do it when the user asks. `ReleaseTag` has to
be a published release. A prerelease will do.

```sh
aws cloudformation deploy --region us-east-1 --stack-name tailrace-image-builder \
  --template-file deploy/cloudformation/image-builder.yaml --capabilities CAPABILITY_IAM \
  --parameter-overrides ComponentVersion=1.2.3 ReleaseTag=v1.2.3
```

Then start both pipelines, whose ARNs are the stack outputs `PipelineArm64Arn` and
`PipelineX86Arn`:

```sh
aws imagebuilder start-image-pipeline-execution --region us-east-1 --image-pipeline-arn <ARN>
```

The AMIs and snapshots they make stay behind and cost money. List them for the user
afterwards, and delete them once they agree.
