package network

import (
	"context"
	"errors"
	"io"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// ListSNAT reports configured outbound rules and their installation state.
func ListSNAT(ctx context.Context, log io.Writer) (NATList[SNATEntry], error) {
	if _, err := identity.PrivilegedUID(); err != nil {
		return natListFailure[SNATEntry]("authorization", err)
	}
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}}
	networks, err := config.LoadNetworks()
	if err != nil {
		query.issue("config", "", err)
		return natListResult(query.report, "unknown", []SNATEntry{})
	}
	table := query.inspectStatusNFT(ctx, "ip", "appnet_snat")["appnet_snat"]
	state, entries, err := snatStatus(networks, table)
	if err != nil {
		query.issue("snat_plan", "", err)
	}
	return natListResult(query.report, state, entries)
}

// ListDNAT reports registered port mappings and their installation state.
func ListDNAT(ctx context.Context, log io.Writer) (NATList[DNATEntry], error) {
	if _, err := identity.PrivilegedUID(); err != nil {
		return natListFailure[DNATEntry]("authorization", err)
	}
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}}
	store, err := openStatusStore(registryDirectory, runtimeDirectory)
	if err != nil {
		query.issue("registry", "", err)
		return natListResult(query.report, "unknown", []DNATEntry{})
	}
	defer store.close()
	if err := store.checkPendingDNAT(); err != nil {
		query.issue("dnat_pending", "", err)
	}
	forwards, err := store.loadForwards()
	if err != nil {
		query.issue("dnat_registry", "", err)
		return natListResult(query.report, "unknown", []DNATEntry{})
	}
	table := query.inspectStatusNFT(ctx, "ip", "appnet_dnat")["appnet_dnat"]
	if len(forwards) == 0 {
		return natListResult(query.report, table.status(nil), []DNATEntry{})
	}

	networks, configErr := config.LoadNetworks()
	if configErr != nil {
		query.issue("config", "", configErr)
	}
	var state hostState
	var hostErr error
	if configErr == nil {
		state, hostErr = inspectHost(ctx, query.commands.host)
		if hostErr != nil {
			query.issue("host_network", "", hostErr)
		}
	}
	query.collectDNAT(ctx, store.entries, forwards, nil, true, networks, state, configErr == nil && hostErr == nil, table)
	entries := make([]DNATEntry, 0, len(query.report.DNAT))
	for _, entry := range query.report.DNAT {
		entries = append(entries, entry.DNATEntry)
	}
	return natListResult(query.report, query.report.Host.DNAT, entries)
}

func natListResult[T any](report StatusReport, state string, entries []T) (NATList[T], error) {
	result := NATList[T]{Version: report.Version, Complete: report.Complete, State: state, Items: entries, Issues: report.Issues}
	if !report.Complete {
		return result, errors.New("could not fully query NAT rules")
	}
	return result, nil
}
