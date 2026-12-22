package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"connectrpc.com/connect"
	distributionv1 "github.com/ttab/elephant-public-api/elephant/distribution/v1"
	"github.com/urfave/cli/v3"
)

const (
	argUsageSource = "<source>"
	argUsageWriter = "<source> <client id or subject>"
)

// applicationSubjectPrefix is how the distribution service normalises a
// client credentials token's subject, and so what a writer is bound as.
const applicationSubjectPrefix = "core://application/"

// ingestSourceCommand builds the "ingest-source" command group for managing
// the sources producers write content as through the ingest API. Like an
// entitlement grant, a source and its writers are a table on the service,
// in effect when they are written, and not part of the configuration that
// "distconf apply" registers.
func ingestSourceCommand(authFlags []cli.Flag) *cli.Command {
	jsonFlag := func(usage string) cli.Flag {
		return &cli.BoolFlag{Name: flagJSON, Usage: usage}
	}

	return &cli.Command{
		Name:        "ingest-source",
		Description: "Register ingest sources, suspend them and manage their writers",
		Commands: []*cli.Command{
			{
				Name: "register",
				Description: "Register a source producers can write as;" +
					" the name is carried by every event the source" +
					" writes, so it names the pipeline, not the client",
				ArgsUsage: argUsageSource,
				Flags: append([]cli.Flag{
					jsonFlag("print the source as JSON"),
				}, authFlags...),
				Action: registerIngestSourceAction,
			},
			{
				Name: "suspend",
				Description: "Refuse the source's writes from the next" +
					" call on; producers back off and retry until it" +
					" is resumed",
				ArgsUsage: argUsageSource,
				Flags: append([]cli.Flag{
					&cli.BoolFlag{
						Name:  flagYes,
						Usage: "suspend without asking for confirmation",
					},
					jsonFlag("print the source as JSON"),
				}, authFlags...),
				Action: setIngestSourceSuspendedAction(true),
			},
			{
				Name:        "resume",
				Description: "Accept the source's writes again",
				ArgsUsage:   argUsageSource,
				Flags: append([]cli.Flag{
					jsonFlag("print the source as JSON"),
				}, authFlags...),
				Action: setIngestSourceSuspendedAction(false),
			},
			{
				Name:        cmdList,
				Description: "List the ingest sources and their writers",
				Flags: append([]cli.Flag{
					jsonFlag("print the sources as JSON"),
				}, authFlags...),
				Action: listIngestSourcesAction,
			},
			{
				Name: "add-writer",
				Description: "Let a client write as the source; the" +
					" client also needs the dist_ingest scope",
				ArgsUsage: argUsageWriter,
				Flags: append([]cli.Flag{
					jsonFlag("print the writer as JSON"),
				}, authFlags...),
				Action: addIngestSourceWriterAction,
			},
			{
				Name: "remove-writer",
				Description: "Unbind a client from the source, in" +
					" effect from its next call",
				ArgsUsage: argUsageWriter,
				Flags: append([]cli.Flag{
					&cli.BoolFlag{
						Name:  flagYes,
						Usage: "remove without asking for confirmation",
					},
					jsonFlag("print the removed writer as JSON"),
				}, authFlags...),
				Action: removeIngestSourceWriterAction,
			},
		},
	}
}

// ingestSourceEntry is the JSON shape of an ingest source.
type ingestSourceEntry struct {
	Name      string              `json:"name"`
	Suspended bool                `json:"suspended"`
	CreatedAt string              `json:"created_at"`
	Writers   []ingestWriterEntry `json:"writers"`
}

// ingestWriterEntry is the JSON shape of a writer binding.
type ingestWriterEntry struct {
	Subject   string `json:"subject"`
	CreatedAt string `json:"created_at"`
}

func entryFromIngestSource(s *distributionv1.IngestSource) ingestSourceEntry {
	// An empty list rather than null, so that a script can iterate it
	// without a special case.
	writers := make([]ingestWriterEntry, 0, len(s.GetWriters()))

	for _, w := range s.GetWriters() {
		writers = append(writers, entryFromIngestWriter(w))
	}

	return ingestSourceEntry{
		Name:      s.GetName(),
		Suspended: s.GetSuspended(),
		CreatedAt: s.GetCreatedAt(),
		Writers:   writers,
	}
}

func entryFromIngestWriter(w *distributionv1.IngestSourceWriter) ingestWriterEntry {
	return ingestWriterEntry{
		Subject:   w.GetSubject(),
		CreatedAt: w.GetCreatedAt(),
	}
}

// sourceArg reads the single source name argument.
func sourceArg(c *cli.Command) (string, error) {
	if c.Args().Len() != 1 || c.Args().First() == "" {
		return "", fmt.Errorf("expected the argument %s", argUsageSource)
	}

	return c.Args().First(), nil
}

// writerArgs reads the source name and the writer's subject from the
// arguments.
func writerArgs(c *cli.Command) (string, string, error) {
	if c.Args().Len() != 2 {
		return "", "", fmt.Errorf(
			"expected the arguments %s", argUsageWriter)
	}

	source := c.Args().Get(0)
	if source == "" {
		return "", "", fmt.Errorf(
			"expected the arguments %s, the source not empty",
			argUsageWriter)
	}

	subject, err := writerSubject(c.Args().Get(1))
	if err != nil {
		return "", "", err
	}

	return source, subject, nil
}

// writerSubject turns a client id into the application subject a writer
// is bound as, and accepts a subject that is already one. Any other
// subject is refused here rather than by the service: a user subject in
// particular, which a person logging in through the client gets, can never
// write as a source.
func writerSubject(arg string) (string, error) {
	if arg == "" {
		return "", errors.New("the writer's client id is empty")
	}

	if !strings.Contains(arg, "://") {
		return applicationSubjectPrefix + arg, nil
	}

	if !strings.HasPrefix(arg, applicationSubjectPrefix) ||
		len(arg) == len(applicationSubjectPrefix) {
		return "", fmt.Errorf(
			"a writer is a client, %q followed by its client id,"+
				" not %q", applicationSubjectPrefix, arg)
	}

	return arg, nil
}

func printIngestSource(c *cli.Command, source ingestSourceEntry, lead string) error {
	if c.Bool(flagJSON) {
		return printJSON(source)
	}

	state := "accepting writes"
	if source.Suspended {
		state = "suspended"
	}

	fmt.Fprintf(os.Stdout, "%s %q, %s, registered at %s, %d writer(s).\n",
		lead, source.Name, state, source.CreatedAt, len(source.Writers))

	return nil
}

// registerIngestSourceAction registers a source. Registering is
// idempotent, so it needs no confirmation: a repeated registration returns
// the existing source.
func registerIngestSourceAction(ctx context.Context, c *cli.Command) error {
	name, err := sourceArg(c)
	if err != nil {
		return err
	}

	clients, err := getDistributionClients(ctx, c)
	if err != nil {
		return fmt.Errorf("get API clients: %w", err)
	}

	resp, err := clients.Configuration.RegisterIngestSource(ctx,
		connect.NewRequest(&distributionv1.RegisterIngestSourceRequest{
			Name: name,
		}))
	if err != nil {
		return fmt.Errorf("register ingest source: %w", err)
	}

	return printIngestSource(c,
		entryFromIngestSource(resp.Msg.GetSource()), "Ingest source")
}

// setIngestSourceSuspendedAction returns an action that suspends or
// resumes a source. Suspending asks first: it stops a feed, even if
// nothing is lost while it is stopped.
func setIngestSourceSuspendedAction(suspended bool) cli.ActionFunc {
	return func(ctx context.Context, c *cli.Command) error {
		name, err := sourceArg(c)
		if err != nil {
			return err
		}

		clients, err := getDistributionClients(ctx, c)
		if err != nil {
			return fmt.Errorf("get API clients: %w", err)
		}

		if suspended && !c.Bool(flagYes) && !askForConfirmation(fmt.Sprintf(
			"Suspend %q? Its writes are refused from the next call"+
				" until it is resumed.", name)) {
			return errors.New("aborted by user")
		}

		resp, err := clients.Configuration.UpdateIngestSource(ctx,
			connect.NewRequest(&distributionv1.UpdateIngestSourceRequest{
				Name:      name,
				Suspended: &suspended,
			}))
		if err != nil {
			return fmt.Errorf("update ingest source: %w", err)
		}

		return printIngestSource(c,
			entryFromIngestSource(resp.Msg.GetSource()), "Ingest source")
	}
}

// listIngestSourcesAction prints the sources, one line per writer, so that
// who may write what reads off the table directly.
func listIngestSourcesAction(ctx context.Context, c *cli.Command) error {
	clients, err := getDistributionClients(ctx, c)
	if err != nil {
		return fmt.Errorf("get API clients: %w", err)
	}

	resp, err := clients.Configuration.ListIngestSources(ctx,
		connect.NewRequest(&distributionv1.ListIngestSourcesRequest{}))
	if err != nil {
		return fmt.Errorf("list ingest sources: %w", err)
	}

	sources := make([]ingestSourceEntry, 0, len(resp.Msg.GetSources()))

	for _, s := range resp.Msg.GetSources() {
		sources = append(sources, entryFromIngestSource(s))
	}

	if c.Bool(flagJSON) {
		return printJSON(sources)
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)

	fmt.Fprintln(w, "SOURCE\tSUSPENDED\tREGISTERED AT\tWRITER\tBOUND AT")

	for _, s := range sources {
		if len(s.Writers) == 0 {
			// A source nobody can write is worth seeing as such.
			fmt.Fprintf(w, "%s\t%t\t%s\t-\t-\n",
				s.Name, s.Suspended, s.CreatedAt)

			continue
		}

		for _, wr := range s.Writers {
			fmt.Fprintf(w, "%s\t%t\t%s\t%s\t%s\n",
				s.Name, s.Suspended, s.CreatedAt,
				wr.Subject, wr.CreatedAt)
		}
	}

	err = w.Flush()
	if err != nil {
		return fmt.Errorf("write the source table: %w", err)
	}

	return nil
}

// addIngestSourceWriterAction binds a writer. Binding is idempotent, so it
// needs no confirmation.
func addIngestSourceWriterAction(ctx context.Context, c *cli.Command) error {
	source, subject, err := writerArgs(c)
	if err != nil {
		return err
	}

	clients, err := getDistributionClients(ctx, c)
	if err != nil {
		return fmt.Errorf("get API clients: %w", err)
	}

	resp, err := clients.Configuration.AddIngestSourceWriter(ctx,
		connect.NewRequest(&distributionv1.AddIngestSourceWriterRequest{
			Source:  source,
			Subject: subject,
		}))
	if err != nil {
		return fmt.Errorf("add ingest source writer: %w", err)
	}

	writer := entryFromIngestWriter(resp.Msg.GetWriter())

	if c.Bool(flagJSON) {
		return printJSON(writer)
	}

	fmt.Fprintf(os.Stdout,
		"%s may write as %q, bound at %s. It also needs the dist_ingest scope.\n",
		writer.Subject, source, writer.CreatedAt)

	return nil
}

// removeIngestSourceWriterAction unbinds a writer. It asks first: the
// client's next write is refused, not the first one after its token
// expires.
func removeIngestSourceWriterAction(ctx context.Context, c *cli.Command) error {
	source, subject, err := writerArgs(c)
	if err != nil {
		return err
	}

	clients, err := getDistributionClients(ctx, c)
	if err != nil {
		return fmt.Errorf("get API clients: %w", err)
	}

	if !c.Bool(flagYes) && !askForConfirmation(fmt.Sprintf(
		"Stop %s writing as %q? It takes effect on its next call.",
		subject, source)) {
		return errors.New("aborted by user")
	}

	resp, err := clients.Configuration.RemoveIngestSourceWriter(ctx,
		connect.NewRequest(&distributionv1.RemoveIngestSourceWriterRequest{
			Source:  source,
			Subject: subject,
		}))
	if err != nil {
		return fmt.Errorf("remove ingest source writer: %w", err)
	}

	removed := resp.Msg.GetWriter()

	if c.Bool(flagJSON) {
		// null when the client was not bound, which is not an error
		// on the service either.
		var out *ingestWriterEntry

		if removed != nil {
			entry := entryFromIngestWriter(removed)
			out = &entry
		}

		return printJSON(out)
	}

	if removed == nil {
		fmt.Fprintf(os.Stdout,
			"%s was not a writer of %q, nothing was removed.\n",
			subject, source)

		return nil
	}

	fmt.Fprintf(os.Stdout, "Removed %s as a writer of %q (bound at %s).\n",
		removed.GetSubject(), source, removed.GetCreatedAt())

	return nil
}
