package main

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"

	"connectrpc.com/connect"
	distributionv1 "github.com/ttab/elephant-public-api/elephant/distribution/v1"
	"github.com/urfave/cli/v3"
)

// Desired sync worker states, matching the distribution service.
const (
	syncStateRunning = "running"
	syncStatePaused  = "paused"
)

const flagSource = "source"

// syncCommand builds the "sync" command group for controlling the
// distribution sync workers, one per repository the deployment follows.
// The auth flags are shared with the other server-facing commands.
func syncCommand(authFlags []cli.Flag) *cli.Command {
	sourceFlags := func() []cli.Flag {
		return append([]cli.Flag{
			&cli.StringFlag{
				Name: flagSource,
				Usage: "sync source to act on, by name; the" +
					" primary when empty",
			},
		}, authFlags...)
	}

	return &cli.Command{
		Name:        "sync",
		Description: "Control the distribution sync workers",
		Commands: []*cli.Command{
			{
				Name:        "start",
				Description: "Resume a sync worker",
				Flags:       sourceFlags(),
				Action:      setSyncStateAction(syncStateRunning),
			},
			{
				Name:        "stop",
				Description: "Pause a sync worker",
				Flags:       sourceFlags(),
				Action:      setSyncStateAction(syncStatePaused),
			},
			{
				Name:        "status",
				Description: "Show a sync worker's status",
				Flags:       sourceFlags(),
				Action:      syncStatusAction,
			},
			{
				Name:        "sources",
				Description: "The repositories the deployment follows",
				Commands: []*cli.Command{
					{
						Name: cmdList,
						Description: "List the sync sources and" +
							" their workers' state",
						Flags: append([]cli.Flag{
							&cli.BoolFlag{
								Name:  flagJSON,
								Usage: "print the sources as JSON",
							},
						}, authFlags...),
						Action: listSyncSourcesAction,
					},
				},
			},
		},
	}
}

// sourceLabel names a sync source in a message, the primary when the
// source flag was left empty.
func sourceLabel(source string) string {
	if source == "" {
		return "the primary sync source"
	}

	return fmt.Sprintf("sync source %q", source)
}

// setSyncStateAction returns an action that sets the desired sync worker
// state.
func setSyncStateAction(desired string) cli.ActionFunc {
	return func(ctx context.Context, c *cli.Command) error {
		clients, err := getDistributionClients(ctx, c)
		if err != nil {
			return fmt.Errorf("get API clients: %w", err)
		}

		source := c.String(flagSource)

		_, err = clients.Configuration.SetSyncState(ctx,
			connect.NewRequest(&distributionv1.SetSyncStateRequest{
				Desired: desired,
				Source:  source,
			}))
		if err != nil {
			return fmt.Errorf("set sync state of %s to %q: %w",
				sourceLabel(source), desired, err)
		}

		fmt.Fprintf(os.Stdout, "Sync worker of %s set to %q.\n",
			sourceLabel(source), desired)

		return nil
	}
}

// syncStatusAction prints the desired and current sync worker state and
// its position in the repository eventlog.
func syncStatusAction(ctx context.Context, c *cli.Command) error {
	clients, err := getDistributionClients(ctx, c)
	if err != nil {
		return fmt.Errorf("get API clients: %w", err)
	}

	source := c.String(flagSource)

	statusRes, err := clients.Configuration.GetSyncStatus(ctx,
		connect.NewRequest(&distributionv1.GetSyncStatusRequest{
			Source: source,
		}))
	if err != nil {
		return fmt.Errorf("get sync status of %s: %w",
			sourceLabel(source), err)
	}

	status := statusRes.Msg

	fmt.Fprintf(os.Stdout, "Source:   %s\n", status.Source)
	fmt.Fprintf(os.Stdout, "Desired:  %s\n", status.Desired)
	fmt.Fprintf(os.Stdout, "Current:  %s\n", status.Current)
	fmt.Fprintf(os.Stdout, "Position: %d\n", status.Position)
	fmt.Fprintf(os.Stdout, "CaughtUp: %t\n", status.CaughtUp)

	return nil
}

// syncSourceEntry is the JSON shape of a sync source.
type syncSourceEntry struct {
	Name           string `json:"name"`
	Primary        bool   `json:"primary"`
	HandoverStatus string `json:"handover_status,omitempty"`
	Desired        string `json:"desired"`
	Current        string `json:"current"`
	Position       int64  `json:"position"`
	CaughtUp       bool   `json:"caught_up"`
}

// listSyncSourcesAction prints the sync sources the process configuration
// declares, the primary first.
func listSyncSourcesAction(ctx context.Context, c *cli.Command) error {
	clients, err := getDistributionClients(ctx, c)
	if err != nil {
		return fmt.Errorf("get API clients: %w", err)
	}

	resp, err := clients.Configuration.ListSyncSources(ctx,
		connect.NewRequest(&distributionv1.ListSyncSourcesRequest{}))
	if err != nil {
		return fmt.Errorf("list sync sources: %w", err)
	}

	sources := make([]syncSourceEntry, 0, len(resp.Msg.GetSources()))

	for _, s := range resp.Msg.GetSources() {
		sources = append(sources, syncSourceEntry{
			Name:           s.GetName(),
			Primary:        s.GetPrimary(),
			HandoverStatus: s.GetHandoverStatus(),
			Desired:        s.GetDesired(),
			Current:        s.GetCurrent(),
			Position:       s.GetPosition(),
			CaughtUp:       s.GetCaughtUp(),
		})
	}

	if c.Bool(flagJSON) {
		return printJSON(sources)
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)

	fmt.Fprintln(w,
		"SOURCE\tPRIMARY\tHANDOVER\tDESIRED\tCURRENT\tPOSITION\tCAUGHT UP")

	for _, s := range sources {
		fmt.Fprintf(w, "%s\t%t\t%s\t%s\t%s\t%d\t%t\n",
			s.Name, s.Primary, dashIfEmpty(s.HandoverStatus),
			s.Desired, dashIfEmpty(s.Current), s.Position, s.CaughtUp)
	}

	err = w.Flush()
	if err != nil {
		return fmt.Errorf("write the source table: %w", err)
	}

	return nil
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}

	return s
}
