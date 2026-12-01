//go:build !linux

package network

import (
	"context"
	"errors"
	"io"
)

var errInventoryPlatform = errors.New("listing Appnet resources requires Linux")

// ListPods reports Appnet services registered to Podman pods.
func ListPods(context.Context, io.Writer) (Inventory[ServiceListEntry], error) {
	return inventoryFailure[ServiceListEntry]("platform", errInventoryPlatform)
}

// ListServices reports all Appnet service registrations and their network information.
func ListServices(context.Context, io.Writer) (Inventory[ServiceListEntry], error) {
	return inventoryFailure[ServiceListEntry]("platform", errInventoryPlatform)
}

// ListBridges reports configured Appnet bridges, their observed IPv4 addresses and their service domains.
func ListBridges(context.Context, io.Writer) (Inventory[BridgeListEntry], error) {
	return inventoryFailure[BridgeListEntry]("platform", errInventoryPlatform)
}

// ListProjects groups Appnet service registrations by project.
func ListProjects(context.Context, io.Writer) (Inventory[ProjectListEntry], error) {
	return inventoryFailure[ProjectListEntry]("platform", errInventoryPlatform)
}

// ListContainers reports standalone containers and members of registered pods.
func ListContainers(context.Context, io.Writer, string) (Inventory[ContainerListEntry], error) {
	return inventoryFailure[ContainerListEntry]("platform", errInventoryPlatform)
}

// ListDNS reports gateway DNS listeners and Appnet hosts records.
func ListDNS(context.Context, io.Writer) (DNSInventory, error) {
	inventory, err := inventoryFailure[DNSListEntry]("platform", errInventoryPlatform)
	return DNSInventory{Inventory: inventory}, err
}

// ListVeths reports the state of recorded Appnet veths.
func ListVeths(context.Context, io.Writer) (Inventory[VethListEntry], error) {
	return inventoryFailure[VethListEntry]("platform", errInventoryPlatform)
}
