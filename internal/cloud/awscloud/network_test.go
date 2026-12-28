package awscloud

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/FlorinAsavoaie/tailrace/internal/awstest"
	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
)

func TestRouteTables(t *testing.T) {
	client := ec2.NewFromConfig(awstest.Config(t))
	ctx := t.Context()
	vpc := *awstest.Must(client.CreateVpc(ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.0.0.0/16")}))(t).Vpc.VpcId
	subnet := func(cidr, az string) string {
		return *awstest.Must(client.CreateSubnet(ctx, &ec2.CreateSubnetInput{VpcId: &vpc, CidrBlock: &cidr, AvailabilityZone: &az}))(t).Subnet.SubnetId
	}
	table := func(subnets ...string) string {
		id := awstest.Must(client.CreateRouteTable(ctx, &ec2.CreateRouteTableInput{VpcId: &vpc}))(t).RouteTable.RouteTableId
		for _, s := range subnets {
			awstest.Must(client.AssociateRouteTable(ctx, &ec2.AssociateRouteTableInput{RouteTableId: id, SubnetId: &s}))(t)
		}
		return *id
	}
	routers := subnet("10.0.1.0/24", "eu-central-1a")
	one := table(routers, subnet("10.0.2.0/24", "eu-central-1a"))
	mixed := table(subnet("10.0.3.0/24", "eu-central-1a"), subnet("10.0.4.0/24", "eu-central-1b"))
	subnet("10.0.5.0/24", "eu-central-1c") // uses the main table
	tables := awstest.Must(client.DescribeRouteTables(ctx, &ec2.DescribeRouteTablesInput{}))(t).RouteTables
	main := ""
	for _, rt := range tables {
		if *rt.VpcId == vpc && isMain(rt) {
			main = *rt.RouteTableId
		}
	}

	n := NewNetwork(client, cloud.Node{Network: vpc, Subnet: routers})
	last := subnet("10.0.6.0/24", "eu-central-1c")
	newENI := func() string {
		return *awstest.Must(client.CreateNetworkInterface(ctx, &ec2.CreateNetworkInterfaceInput{SubnetId: &last}))(t).NetworkInterface.NetworkInterfaceId
	}
	eni, other := newENI(), newENI()
	dest := netip.MustParsePrefix("100.64.0.0/10")
	unused := table()
	find := func(id string) cloud.RouteTable {
		tables, _, err := n.RouteTables(ctx)
		for _, rt := range awstest.Must(tables, err)(t) {
			if rt.ID == id {
				return rt
			}
		}
		t.Fatalf("%s was not found", id)
		return cloud.RouteTable{}
	}
	// Once to create the route, and once to replace it.
	for _, target := range []string{other, eni} {
		if err := n.SetRoute(ctx, find(one), dest, target); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]cloud.RouteTable{}
	found, remote, err := n.RouteTables(ctx)
	for _, rt := range awstest.Must(found, err)(t) {
		got[rt.ID] = rt
	}
	if len(remote.Ranges) != 0 || remote.Err != nil {
		t.Errorf("remote = %+v without a transit gateway", remote)
	}
	if len(got) != 3 || got[unused].ID != "" {
		t.Errorf("got %d tables, want only the 3 of this VPC that subnets use", len(got))
	}
	for id, want := range map[string]struct {
		zone    string
		subnets []string
	}{
		one:   {"eu-central-1a", []string{"10.0.1.0/24", "10.0.2.0/24"}},
		mixed: {"", []string{"10.0.3.0/24", "10.0.4.0/24"}},
		main:  {"eu-central-1c", []string{"10.0.5.0/24", "10.0.6.0/24"}},
	} {
		var subnets []string
		for _, p := range got[id].Subnets {
			subnets = append(subnets, p.String())
		}
		if got[id].Zone != want.zone || !slices.Equal(subnets, want.subnets) {
			t.Errorf("%s = %+v, want %+v", id, got[id], want)
		}
	}
	want := []cloud.Route{{Dest: netip.MustParsePrefix("10.0.0.0/16"), Local: true}, {Dest: dest, NextHop: eni}}
	if !slices.Equal(got[one].Routes, want) {
		t.Errorf("routes = %+v, want %+v", got[one].Routes, want)
	}
}
