# tailrace

A daemon for Tailscale subnet routers on EC2. Run it on several routers and they
share the work of connecting VPC route tables to the tailnet, and stand in for
each other.

Each route table is served by one router at a time, which advertises the table's
subnets to the tailnet and is the target of its tailnet routes. So traffic takes
the same router both ways, which it has to without SNAT. A router in the same
availability zone as the subnets is preferred, and another one takes over if it
fails. [docs/architecture.md](docs/architecture.md) explains how.

The daemon finds the route tables itself: all those of its VPC that subnets use.
It advertises these subnets, and what the routers reach through a
[transit gateway](#transit-gateways). Other routes, such as those to peering
connections, are not advertised.

## Configuration

The daemon is configured by environment variables only, and those come from the
instance's cloud-config, the same on all routers. cloud-init writes them to
`/etc/default/tailrace`, where the systemd unit reads them:

```yaml
#cloud-config
write_files:
  - path: /etc/default/tailrace
    content: |
      TAILRACE_DYNAMODB_TABLE=tailscale-routers
```

[test/stack.yaml](test/stack.yaml) has a complete cloud-config, which also
installs Tailscale and the daemon. cloud-init writes files only on an instance's
first boot, so replace the routers to change something. `tailrace check-config`
checks the variables in its environment without doing anything else.

All names start with `TAILRACE_`. Lists are separated by commas.

| Variable | Default | |
|---|---|---|
| `DYNAMODB_TABLE` | required on AWS | where the routers coordinate |
| `INCLUDE_CIDRS` | everything | advertises only what is in these ranges |
| `EXCLUDE_CIDRS` | nothing | doesn't advertise what is in these ranges, even if included |
| `DESTINATIONS` | `100.64.0.0/10` | what the network reaches through the tailnet; add `fd7a:115c:a1e0::/48` for IPv6 |
| `CLUSTER` | `default` | separates groups sharing a DynamoDB table |
| `LAUNCH_HOOK` | none | the lifecycle hook with which an Auto Scaling group waits for new routers, see [below](#operation) |
| `PROVIDER` | `aws` | the cloud; there is only this one so far |
| `SAME_ZONE_ONLY` | `false` | routers serve only route tables of their own zone, see [below](#operation); must be the same on all routers |
| `DRY_RUN` | `false` | logs changes instead of making them, and takes no part in elections |
| `SOCKET` | the platform's | tailscaled's socket |
| `INSTANCE_ID`, `ZONE`, `NEXT_HOP`, `NETWORK`, `SUBNET` | from instance metadata | this router; on AWS the next hop, which routes point at, is a network interface ID, and the network a VPC ID. If you set both of these, transit gateways are ignored unless you set the subnet too |

The daemon refuses to start with unknown variables of that prefix, so that typos
don't go unnoticed. The AWS SDK's own variables work as well: `AWS_REGION`
overrides the region, and hosts without IPv4 internet access need
`AWS_USE_DUALSTACK_ENDPOINT=true`.

## What is advertised

**By default, every subnet of the VPC**, including those with databases, and
everything that the routers reach through a [transit gateway](#transit-gateways). Who may
use them is up to Tailscale: `autoApprovers` decide which are routed, and the
access rules who reaches them. The rules of a new tailnet allow everything, so
review them first.

`INCLUDE_CIDRS` and `EXCLUDE_CIDRS` narrow that down: what is advertised is the
VPC's subnets and the ranges behind transit gateways, limited to the former if it is
set, without the latter. One that is only partly selected is split. The lists must be the same on all routers.
They decide what is advertised and are no replacement for access rules.

Subnets in Tailscale's own ranges, which include `100.64.0.0/10`, are never
advertised. New subnets and route tables are noticed within 2 minutes.

The daemon leaves the routes of these route tables alone, and doesn't advertise
their subnets:

- those without any selected subnet. It doesn't remove a route that it created
  before you excluded them;
- those that already lead a destination to something other than a network
  interface, such as a transit gateway. It logs a warning about them.

It does replace routes that lead to any network interface, since that may be a
router that is gone.

Two groups of routers can share a VPC if they have different `CLUSTER` names and
their lists don't select subnets of the same route table.

### Transit gateways

Routers also serve other VPCs, and whatever else is attached to a transit gateway,
if the gateway is attached to their VPC. They advertise the destinations that the
route table of their own subnet sends to a transit gateway, so there is nothing to
configure in the daemon. Default routes and routes to prefix lists are ignored.

It needs these static routes, which the daemon doesn't create or check:

| Where | Destination | Target |
|---|---|---|
| route table of the routers' subnets | the ranges to reach | the transit gateway |
| route tables of the other VPCs | `100.64.0.0/10` | the transit gateway |
| route table of the transit gateway | `100.64.0.0/10` | the attachment of the routers' VPC |

- **All subnets of the attachment in the routers' VPC must use the same route table.**
  Its leader advertises the ranges, and gets the answers. If they use several, the
  daemon logs a warning and doesn't advertise the ranges.
- **All routers need the same routes** to transit gateways.
- **`autoApprovers`** must cover the ranges, like the VPC's own.
- **The routers' security group** must allow traffic from the ranges, not only answers.
  A router that takes over doesn't know the open connections, so they would break.
- **The servers' security groups** must allow `100.64.0.0/10`.
- **One router carries all of this traffic.**
- **With `SAME_ZONE_ONLY`** nobody serves the ranges if the attachment has subnets in
  several zones.

## Requirements

- **Tailnet policy:** `autoApprovers` for the VPC's range. Routers advertise
  another zone's subnets only when they are needed, which is no time to wait for
  somebody to approve them. A router without approval for any of a route table's
  subnets is passed over. If only some are approved, it serves those and logs a
  warning about the others.

  ```json
  "autoApprovers": {"routes": {"10.0.0.0/16": ["tag:aws-router"]}}
  ```

  The rule must cover smaller ranges as well, as this one does, because a router
  that takes over [advertises each subnet as two halves](docs/architecture.md#when-the-old-leader-is-gone)
  for a while. The routers should also be allowed to see each other in the
  tailnet. Otherwise they can't tell that Tailscale has lost one whose daemon is
  still running.
- **DynamoDB:** a table with the string keys `cluster` (partition) and `id`
  (sort), and time to live enabled on `expires`. Without that, routers and route
  tables that no longer exist leave items behind forever.
- **IAM:** `ec2:DescribeRouteTables` and `ec2:DescribeSubnets` on `*`;
  `ec2:CreateRoute` and `ec2:ReplaceRoute` on the VPC's route tables, which the
  condition key `ec2:Vpc` can express. If you allow fewer, exclude the subnets of
  the others;
  `ec2:DescribeTransitGatewayVpcAttachments` on `*` if the routers' subnets have
  routes to a [transit gateway](#transit-gateways). Without it, only the VPC's subnets
  are advertised;
  `ec2:ModifyNetworkInterfaceAttribute` on the routers' network interfaces, which
  the condition key `ec2:Attribute` can limit to `SourceDestCheck`;
  `dynamodb:DescribeTable`, `Query`, `PutItem` and `DeleteItem` on the DynamoDB table.
  With `LAUNCH_HOOK`, also `autoscaling:DescribeAutoScalingInstances` on `*` and
  `autoscaling:CompleteLifecycleAction` on the Auto Scaling group.
- **Instance:** IP forwarding enabled, which the package does for IPv4. The daemon
  turns off the source/destination check itself, and takes no lead until that has
  worked.
- **DNS:** `tailscale set --accept-dns=false`. Otherwise the router's DNS goes
  through tailscaled, and the daemon can't reach AWS while that is down.
- **CloudFormation and Terraform:** don't declare the tailnet routes. The daemon
  creates and owns them. Terraform removes them from an `aws_route_table` with
  inline `route` blocks, so use separate `aws_route` resources there.

[test/stack.yaml](test/stack.yaml) shows all of it, set up from cloud-init.

## Joining the tailnet with an AWS role

Routers can log in without an auth key, by proving their IAM role to Tailscale:

1. Turn on outbound identity federation for the AWS account, once. CloudFormation
   has no resource for it:
   `aws iam enable-outbound-web-identity-federation`. It prints the issuer.
2. In Tailscale, define a tag for the routers in `tagOwners` (`[]` will do), list
   it in `autoApprovers`, and create an OpenID Connect trust credential with that
   issuer, the role's ARN as the subject, the `auth_keys` scope and the tag.
3. Allow the role `sts:GetWebIdentityToken` for the audience
   `api.tailscale.com/<client ID>`.
4. Log in with

   ```sh
   tailscale up '--client-id=<client ID>?ephemeral=true&preauthorized=true' \
     --audience=api.tailscale.com/<client ID> --advertise-tags=tag:aws-router \
     --snat-subnet-routes=false --accept-dns=false
   ```

Whoever can use the role can join the tailnet with that tag. The client ID isn't
a secret. [test/stack.yaml](test/stack.yaml) does this in a systemd unit, so that
a router with its Tailscale state in memory logs in again after a reboot.

## Installing

On Amazon Linux 2023, add the package repositories of Tailscale, which tailrace
requires, and of tailrace, and install the package:

```sh
sudo dnf install -y 'dnf-command(config-manager)'
sudo dnf config-manager --add-repo \
  https://pkgs.tailscale.com/stable/amazon-linux/2023/tailscale.repo
sudo dnf config-manager --add-repo \
  https://rpm.easyhacks.net/tailrace/amzn2023/tailrace.repo
sudo dnf install -y tailrace
```

`dnf upgrade` then installs new versions as well. For release candidates, add
`--enablerepo=tailrace-rc`. The packages themselves come from the
[releases](https://github.com/FlorinAsavoaie/tailrace/releases).

The package also enables IPv4 forwarding and the service, which starts tailscaled
as well. Without [configuration](#configuration) the daemon doesn't run, so the
package can be part of an image. Otherwise start it with
`systemctl start tailrace`, or reboot.

Neither the package nor the repository is signed yet. To check that it was built from this repository,
download it and run

```sh
gh attestation verify tailrace.amzn2023.aarch64.rpm --repo FlorinAsavoaie/tailrace
```

For other distributions, the releases contain the bare binaries. Install one as
`/usr/bin/tailrace` along with [the systemd unit](deploy/systemd/tailrace.service),
and enable IP forwarding.

The daemon owns the list of advertised routes and removes everything else from
it, except exit node routes. Because it changes tailscaled's preferences, later
changes should be made with `tailscale set`; `tailscale up` insists on repeating
every non-default setting.

## Operation

- **Rebooting or terminating** a machine hands its route tables over first.
  Restarting only the daemon changes nothing.
- **Returning routers** take their own zone back after being healthy for 30
  seconds.
- **Replace routers one at a time**, and wait for the new one to be ready before
  terminating the next. Replacing all three at once took every zone down for 34
  seconds. An Auto Scaling group considers an instance ready long before that,
  unless it has a lifecycle hook for `autoscaling:EC2_INSTANCE_LAUNCHING`. Name it
  in `LAUNCH_HOOK`, and the daemon completes it when the router can take over from
  others. Let the hook's default result be `ABANDON`, so that an instance that
  never gets there is replaced. A hook for terminating isn't needed.
- **Run at least three routers** if you can. With only two, it can take a minute
  until one notices that the other has lost Tailscale while its machine still
  runs.
- **With `SAME_ZONE_ONLY`** routers of other zones never stand in. A zone whose only
  router is gone or rebooting is cut off from the tailnet until it is back, so run
  two routers per zone. Nobody serves route tables with subnets in several zones.
  The daemon warns about route tables that nobody may serve.
- **Without DynamoDB** everything stays as it is, but nobody takes over from a
  router that fails.

## Cost of DynamoDB

The capacity of the DynamoDB table decides how often the routers check in, and so
both the cost and how soon they notice a missing heartbeat. There is nothing to
configure in the daemon, which [adapts to the capacity](docs/architecture.md#pace).
For three routers, at the prices of us-east-1:

| Read and write units, each | Per month | Heartbeat | Gone after |
|---|---|---|---|
| 1 | $0.57 | 4 s | 20 s |
| 2 | $1.14 | 2 s | 10 s |
| 3 | $1.71 | 1.3 s | 7 s |
| 4 or more | from $2.28 | 1 s | 5 s |
| on demand | about $3 | 2 s | 10 s |

With three or more routers, a failure is usually noticed sooner by other means, so
the difference matters most when only two are left. The shorter the time, the more
likely a short outage of DynamoDB causes a needless failover.

More routers need more units: beyond three per unit, the daemon warns that the
capacity is too small. The numbers hold for up to about a dozen routers with a
route table each. Beyond that every read costs more. Watch the table's
`WriteThrottleEvents` and `ReadThrottleEvents`.

## What a failover costs

Measured with 100 busy and 20 idle TCP connections per zone, from a MacBook. It gives
up on a busy connection after about 19 seconds without an answer.

| What happens to the router | Path down | Connections lost |
|---|---|---|
| Clean reboot | 0.8 s | none |
| Takes its zone back | 0.8–1.0 s | none |
| Replaced by its Auto Scaling group, with `LAUNCH_HOOK` | 0.7–1.2 s | none (30 busy ones per zone, no idle ones) |
| `tailscale down` | 1.4 s | none |
| Crash | 4.7–4.9 s | none |
| Tailscale cut off, machine still running | 4.7 s | none |
| The same, with only one other router left | until Tailscale notices, once 69 s | all busy ones |

When a router fails without handing over, connections to the other zones are
affected too: they stall for about 0.6 s, once or twice, and a few new ones fail.
The likely cause is the client's Tailscale updating its routes. Only a Mac was
tested as the client.
