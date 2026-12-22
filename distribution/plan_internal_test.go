package distribution

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/ttab/distconf"
	distributionv1 "github.com/ttab/elephant-public-api/elephant/distribution/v1"
	"github.com/ttab/elephant-public-api/elephant/distribution/v1/distributionv1connect"
)

// The distribution service stores the compiled rendition configuration,
// with the per-kind defaults resolved. If we sent the raw configuration
// the active generation would never match the desired one, and every apply
// would report the same diff.
func TestRenditionConfigToRPCResolvesDefaults(t *testing.T) {
	entry := renditionConfigToRPC(RenditionsConfig{
		Kind: "image",
		Sources: []RenditionSourceConfig{
			{
				Name:       "tt-archive",
				Namespace:  "mm",
				LinkTypes:  []string{"tt/picture"},
				URIPattern: "^https?://tt\\.se/media/image/sdl([A-Za-z0-9._-]+)$",
			},
			{
				Name:       "repo",
				Namespace:  "repo",
				BlockTypes: []string{"core/graphic"},
				LinkRel:    "graphic",
				URIPattern: "^repo://([A-Za-z0-9._-]+)$",
			},
		},
	})

	defaulted := entry.Sources[0]

	if !slices.Equal(defaulted.BlockTypes, []string{"core/image"}) {
		t.Errorf("got block types %v, want [core/image]",
			defaulted.BlockTypes)
	}

	if defaulted.LinkRel != "image" {
		t.Errorf("got link rel %q, want image", defaulted.LinkRel)
	}

	explicit := entry.Sources[1]

	if !slices.Equal(explicit.BlockTypes, []string{"core/graphic"}) {
		t.Errorf("got block types %v, want [core/graphic]",
			explicit.BlockTypes)
	}

	if explicit.LinkRel != "graphic" {
		t.Errorf("got link rel %q, want graphic", explicit.LinkRel)
	}
}

// Kinds without built-in defaults are left as declared; the server rejects
// the registration if they are incomplete, and inventing values here would
// hide that.
func TestRenditionConfigToRPCUnknownKind(t *testing.T) {
	entry := renditionConfigToRPC(RenditionsConfig{
		Kind: "audio",
		Sources: []RenditionSourceConfig{
			{
				Name:       "repo",
				Namespace:  "repo",
				URIPattern: "^repo://([A-Za-z0-9._-]+)$",
			},
		},
	})

	src := entry.Sources[0]

	if len(src.BlockTypes) != 0 || src.LinkRel != "" {
		t.Errorf("got block types %v and link rel %q, want both empty",
			src.BlockTypes, src.LinkRel)
	}
}

// ownedRenditions is an image configuration with one source restricted to
// two owners, in the order given.
func ownedRenditions(owners ...string) RenditionsConfig {
	return RenditionsConfig{
		Kind: "image",
		Sources: []RenditionSourceConfig{
			{
				Name:       "erepo",
				Namespace:  "erepo",
				LinkTypes:  []string{"core/image"},
				URIPattern: "^core://image/([0-9a-f-]+)$",
				Owners:     owners,
			},
		},
	}
}

// The owners are a set: the payload carries them in a canonical order, and
// a source that names none sends none, which is how an unrestricted source
// reads back.
func TestRenditionConfigToRPCOwners(t *testing.T) {
	entry := renditionConfigToRPC(ownedRenditions("suomi", "emergency-ecms"))

	got := entry.Sources[0].GetOwners()
	if !slices.Equal(got, []string{"emergency-ecms", "suomi"}) {
		t.Errorf("got the owners %v, want [emergency-ecms suomi]", got)
	}

	unrestricted := renditionConfigToRPC(ownedRenditions())

	if unrestricted.Sources[0].Owners != nil {
		t.Errorf("got the owners %v for an unrestricted source, want nil",
			unrestricted.Sources[0].Owners)
	}
}

// Adding, changing or dropping a source's owners changes which namespace a
// document's links are minted in, so each is an update the plan shows; a
// reordering is not, whether it is the HCL or the active generation that
// holds them in another order.
func TestPlanRenditionOwners(t *testing.T) {
	plan := func(
		t *testing.T, desired RenditionsConfig,
		active *distributionv1.RenditionConfiguration,
	) []string {
		t.Helper()

		_, changes, err := planRenditions(
			&Config{Renditions: []RenditionsConfig{desired}},
			map[string]*distributionv1.RenditionConfiguration{
				"image": active,
			},
			map[string]bool{"core/image": true})
		if err != nil {
			t.Fatalf("plan renditions: %v", err)
		}

		return describeChanges(changes)
	}

	unrestricted := renditionConfigToRPC(ownedRenditions())

	added := plan(t, ownedRenditions("emergency-ecms"), unrestricted)

	if len(added) != 1 ||
		!strings.HasPrefix(added[0], `~ update "image" rendition configuration:`) {
		t.Fatalf("got the changes %v, want one update", added)
	}

	if !diffLine(added[0], "+", `"owners": [`) ||
		!diffLine(added[0], "+", `"emergency-ecms"`) {
		t.Errorf("the update does not show the owners:\n%s", added[0])
	}

	owned := renditionConfigToRPC(ownedRenditions("emergency-ecms"))

	changed := plan(t, ownedRenditions("suomi"), owned)

	if len(changed) != 1 ||
		!diffLine(changed[0], "-", `"emergency-ecms"`) ||
		!diffLine(changed[0], "+", `"suomi"`) {
		t.Errorf("got the changes %v, want the owner swapped", changed)
	}

	dropped := plan(t, ownedRenditions(), owned)

	if len(dropped) != 1 || !diffLine(dropped[0], "-", `"owners": [`) {
		t.Errorf("got the changes %v, want the owners removed", dropped)
	}

	// The active generation was registered with the owners in another
	// order, by an older distconf or by hand.
	reversed := renditionConfigToRPC(ownedRenditions("emergency-ecms", "suomi"))
	slices.Reverse(reversed.Sources[0].Owners)

	if got := plan(t, ownedRenditions("suomi", "emergency-ecms"), reversed); len(got) != 0 {
		t.Errorf("reordered owners report changes: %v", got)
	}
}

// An apply followed by a plan reports nothing for owned rendition sources.
func TestApplyThenPlanRenditionOwners(t *testing.T) {
	ctx := context.Background()

	conf := &Config{
		Renditions: []RenditionsConfig{
			ownedRenditions("suomi", "emergency-ecms"),
		},
	}

	stub := stubConfiguration{}
	clients := StaticClients{Configuration: &stub}

	plan, err := BuildPlan(ctx, &clients, conf, nil, "first")
	if err != nil {
		t.Fatalf("build the first plan: %v", err)
	}

	_, err = plan.Execute(ctx, &clients)
	if err != nil {
		t.Fatalf("execute the plan: %v", err)
	}

	sent := stub.registered.GetRenditions()

	if len(sent) != 1 || !slices.Equal(
		sent[0].GetSources()[0].GetOwners(),
		[]string{"emergency-ecms", "suomi"}) {
		t.Fatalf("the registration carried the renditions %v", sent)
	}

	next, err := BuildPlan(ctx, &clients, conf, nil, "second")
	if err != nil {
		t.Fatalf("build the second plan: %v", err)
	}

	if next.HasChanges() {
		t.Errorf("the plan after the apply reports %d changes: %v",
			len(next.Changes), describeChanges(next.Changes))
	}
}

// A delivery field name is one field per type, so the declarations are a
// set and their order in the HCL is not information. If the conversion did
// not put them in a canonical order, reordering two blocks would print a
// diff line and register a whole new configuration generation - on every
// apply, forever, since the server would keep storing the order it was
// last sent.
func TestDeliveryFieldsToRPC(t *testing.T) {
	if got := deliveryFieldsToRPC(nil); got != nil {
		t.Errorf("got %v for an empty set, want nil", got)
	}

	fields := []DeliveryFieldConfig{
		{
			Name:        "section",
			Kind:        KindKeyword,
			Expression:  ".links(rel='section')@{uuid}",
			Description: "The section.",
		},
		{
			Name:       "headline",
			Kind:       KindText,
			Expression: "@{title}",
		},
		{
			Name:       "newsvalue",
			Kind:       KindNumber,
			Expression: ".meta(type='core/newsvalue')@{value}",
		},
	}

	converted := deliveryFieldsToRPC(fields)

	names := make([]string, len(converted))
	for i, f := range converted {
		names[i] = f.GetName()
	}

	if !slices.Equal(names, []string{"headline", "newsvalue", "section"}) {
		t.Errorf("got the order %v, want it sorted by name", names)
	}

	section := converted[2]

	if section.GetKind() != KindKeyword ||
		section.GetExpression() != ".links(rel='section')@{uuid}" ||
		section.GetDescription() != "The section." {
		t.Errorf("field not converted whole: %+v", section)
	}

	reordered := deliveryFieldsToRPC([]DeliveryFieldConfig{
		fields[2], fields[0], fields[1],
	})

	if !deliveryFieldsEqual(converted, reordered) {
		t.Error("reordering the blocks is not a no-op")
	}

	// The description is what an editor shows beside the name, so a
	// change to it is a change an apply has to carry.
	described := slices.Clone(fields)
	described[1].Description = "The headline."

	if deliveryFieldsEqual(converted, deliveryFieldsToRPC(described)) {
		t.Error("a description-only change compares equal")
	}
}

// rendererTestConfig is a configuration with one script and one remote
// renderer, defaults resolved the way ReadConfigFromDirectory resolves
// them.
func rendererTestConfig() *Config {
	return &Config{
		Documents: []DocumentConfig{
			{Type: "core/article"},
		},
		HTMLRendering: []HTMLRenderingConfig{
			{
				ImageVariant:  DefaultImageVariant,
				DocumentTypes: []string{"core/article"},
			},
		},
		Renderers: []RendererConfig{
			{
				Name:         "factbox",
				Kind:         RendererKindJS,
				Revision:     1,
				ScriptFile:   "factbox.js",
				Script:       "export function render() {}",
				PolicyPreset: PolicyPresetStrict,
				CircuitBreaker: &CircuitBreakerConfig{
					Timeout: DefaultRendererTimeout,
				},
			},
			{
				Name:         "chart",
				Kind:         RendererKindRemote,
				Revision:     2,
				URL:          "https://renderers.example.com/chart",
				PolicyPreset: PolicyPresetRichText,
				CircuitBreaker: &CircuitBreakerConfig{
					Timeout:          DefaultRendererTimeout,
					FailureThreshold: DefaultRendererFailureThreshold,
					OpenDuration:     DefaultRendererOpenDuration,
					MaxInFlight:      DefaultRendererMaxInFlight,
				},
			},
		},
	}
}

// fullRendererTestConfig is rendererTestConfig with everything that has to
// survive a trip through the API messages: triggers, a spelled-out policy,
// an element that allows no attributes, and the settings that only mean
// something for a remote endpoint.
func fullRendererTestConfig() *Config {
	conf := rendererTestConfig()

	conf.Renderers[0].PolicyPreset = ""
	conf.Renderers[0].Policy = &RendererPolicyConfig{
		Elements: []string{"aside", "p", "a"},
		Attributes: map[string][]string{
			"a": {"href"},
			// An element that allows the element and no
			// attributes on it.
			"aside": {},
		},
		URLSchemes: []string{"https"},
	}
	conf.Renderers[0].Triggers = []RendererTriggerConfig{
		{BlockTypes: []string{"core/factbox"}},
		{Roles: []string{"sidebar"}},
	}
	conf.Renderers[0].DocumentTypes = []string{"core/article"}

	conf.Renderers[1].Triggers = []RendererTriggerConfig{
		{BlockTypes: []string{"tt/chart"}, Roles: []string{"body"}},
	}

	return conf
}

// The two conversions have to be each other's inverse: the active
// generation is read back through one what the apply sent through the
// other, so anything the pair does not preserve is a diff that every apply
// reports and no apply settles.
func TestRenderersRoundTripThroughRPC(t *testing.T) {
	conf := fullRendererTestConfig()

	desired, changes, err := planRenderers(conf, nil)
	if err != nil {
		t.Fatalf("plan renderers: %v", err)
	}

	if len(changes) == 0 {
		t.Fatal("no changes against an empty deployment")
	}

	active := htmlRenderingFromRPC(htmlRenderingToRPC(desired))

	if !reflect.DeepEqual(desired, active) {
		t.Errorf("the round trip is not the identity:\n got %+v\nwant %+v",
			active, desired)
	}

	// The same thing said as a plan, which is what an operator sees: a
	// plan run against the generation the previous apply registered has
	// nothing to report.
	_, changes, err = planRenderers(conf, active)
	if err != nil {
		t.Fatalf("plan against the round-tripped configuration: %v", err)
	}

	if len(changes) != 0 {
		t.Errorf("got %d changes after a round trip: %v",
			len(changes), describeChanges(changes))
	}
}

// There is deliberately no test here for RendererConfiguration.full_document,
// the field an earlier draft used to ask for the whole document beside the
// blocks a renderer claimed. Every invoked renderer is handed the whole
// document now, so nothing can set the flag and nothing may read it -
// rendererToRPC/rendererFromRPC say why - and elephant-public-api v0.0.13
// *reserves* field 6, which is what makes the guarantee the contract's
// rather than a test's. A test could only state it by naming a generated
// field that the very next dependency bump removes, so it would break the
// build in exactly the upgrade window it reasoned about. What an operator
// can still do wrong is keep the attribute in their HCL, and that is
// refused, pinned by config_test.go's "the full_document flag of the
// block-claiming draft".

// An absent message and an empty one say the same thing - no type renders
// HTML and no renderer is registered - so they have to read the same way.
// An empty one read as a configuration would diff against a desired nil on
// every run, and the apply that carries the removal out sends nothing,
// which is what comes back as the empty message again.
func TestHTMLRenderingFromRPCEmpty(t *testing.T) {
	if spec := htmlRenderingFromRPC(nil); spec != nil {
		t.Errorf("got %+v for an absent message, want nil", spec)
	}

	spec := htmlRenderingFromRPC(&distributionv1.HTMLRenderingConfiguration{})
	if spec != nil {
		t.Errorf("got %+v for an empty message, want nil", spec)
	}

	if msg := htmlRenderingToRPC(nil); msg != nil {
		t.Errorf("got %+v for an absent spec, want nil", msg)
	}
}

// An empty image variant is the default, so a generation that stored it
// compiled and one that stored it as sent have to plan alike.
func TestHTMLRenderingFromRPCDefaultsTheImageVariant(t *testing.T) {
	spec := htmlRenderingFromRPC(&distributionv1.HTMLRenderingConfiguration{
		DocumentTypes: []string{"core/article"},
	})

	if spec == nil {
		t.Fatal("no spec for a message with document types")
	}

	if spec.ImageVariant != DefaultImageVariant {
		t.Errorf("got the image variant %q, want the default %q",
			spec.ImageVariant, DefaultImageVariant)
	}
}

// A js renderer reads the circuit breaker timeout and nothing else, and the
// configuration refuses the other three settings on one - so a generation
// that answers with them filled in, as it would if the service materialized
// the defaults it compiles, must not read as a change nothing can express.
func TestRendererFromRPCIgnoresRemoteBreakerSettingsOnAScript(t *testing.T) {
	spec := rendererFromRPC(&distributionv1.RendererConfiguration{
		Name:     "factbox",
		Kind:     RendererKindJS,
		Revision: 1,
		Script:   "export function render() {}",
		CircuitBreaker: &distributionv1.RendererCircuitBreaker{
			Timeout:          DefaultRendererTimeout,
			FailureThreshold: DefaultRendererFailureThreshold,
			OpenDuration:     DefaultRendererOpenDuration,
			MaxInFlight:      DefaultRendererMaxInFlight,
		},
	})

	breaker := spec.CircuitBreaker

	if breaker == nil {
		t.Fatal("the breaker was dropped whole")
	}

	if breaker.Timeout != DefaultRendererTimeout {
		t.Errorf("got the timeout %q, want %q",
			breaker.Timeout, DefaultRendererTimeout)
	}

	if breaker.FailureThreshold != 0 || breaker.OpenDuration != "" ||
		breaker.MaxInFlight != 0 {
		t.Errorf("remote-only breaker settings read on a script renderer: %+v",
			breaker)
	}
}

// stubConfiguration answers the two RPCs a plan makes, and stores what it
// was registered with the way the service does - so a second plan against
// it is the apply-then-plan an operator runs.
//
// The embedded interface is nil on purpose: a plan reaches nothing else on
// the service, and a call that does panics here rather than being answered
// with something plausible.
type stubConfiguration struct {
	distributionv1connect.ConfigurationServiceClient

	generation *distributionv1.ConfigGeneration
	registered *distributionv1.RegisterConfigGenerationRequest

	// reindexNeeded is what the registration reports back.
	reindexNeeded []*distributionv1.GateCoverage
}

func (s *stubConfiguration) GetActiveConfigGeneration(
	_ context.Context,
	_ *connect.Request[distributionv1.GetActiveConfigGenerationRequest],
) (*connect.Response[distributionv1.GetActiveConfigGenerationResponse], error) {
	return connect.NewResponse(&distributionv1.GetActiveConfigGenerationResponse{
		Generation: s.generation,
	}), nil
}

func (s *stubConfiguration) RegisterConfigGeneration(
	_ context.Context,
	creq *connect.Request[distributionv1.RegisterConfigGenerationRequest],
) (*connect.Response[distributionv1.RegisterConfigGenerationResponse], error) {
	req := creq.Msg

	s.registered = req

	s.generation = &distributionv1.ConfigGeneration{
		Id:         s.generation.GetId() + 1,
		Types:      req.GetTypes(),
		Renditions: req.GetRenditions(),
		Renderers:  req.GetRenderers(),

		Entitlements: req.GetEntitlements(),
	}

	return connect.NewResponse(&distributionv1.RegisterConfigGenerationResponse{
		Generation:    s.generation,
		ReindexNeeded: s.reindexNeeded,
	}), nil
}

// The whole point of resolving the defaults before the payload is built:
// an apply followed by a plan reports nothing. The renderer diff is in
// Plan.Changes, so a renderer configuration that read as changed here
// would register a new generation on every run.
func TestApplyThenPlanIsAFixpoint(t *testing.T) {
	ctx := context.Background()

	// No document blocks: the types would have to be declared by a loaded
	// schema, and this is about the renderers.
	conf := fullRendererTestConfig()
	conf.Documents = nil

	stub := stubConfiguration{}
	clients := StaticClients{Configuration: &stub}

	plan, err := BuildPlan(ctx, &clients, conf, nil, "first")
	if err != nil {
		t.Fatalf("build the first plan: %v", err)
	}

	if !plan.HasChanges() {
		t.Fatal("the first plan reports no changes")
	}

	_, err = plan.Execute(ctx, &clients)
	if err != nil {
		t.Fatalf("execute the plan: %v", err)
	}

	sent := stub.registered.GetRenderers()

	if sent == nil {
		t.Fatal("the registration carried no HTML rendering configuration")
	}

	if len(sent.GetRenderers()) != 2 {
		t.Fatalf("got %d renderers in the payload, want 2",
			len(sent.GetRenderers()))
	}

	// The script content travels with the generation, not the path.
	if sent.GetRenderers()[0].GetScript() != "export function render() {}" {
		t.Errorf("the payload carries the script as %q",
			sent.GetRenderers()[0].GetScript())
	}

	next, err := BuildPlan(ctx, &clients, conf, nil, "second")
	if err != nil {
		t.Fatalf("build the second plan: %v", err)
	}

	if next.HasChanges() {
		t.Errorf("the plan after the apply reports %d changes: %v",
			len(next.Changes), describeChanges(next.Changes))
	}
}

// describeChanges renders the changes for a failure message.
func describeChanges(changes []distconf.ConfigurationChange) []string {
	out := make([]string, len(changes))

	for i, c := range changes {
		op, message := c.Describe()
		out[i] = string(op) + " " + message
	}

	return out
}

// A configuration that declares neither block sends nothing at all: a
// deployment that never asked for HTML rendering must not have a block of
// defaults registered on its behalf.
func TestPlanRenderersEmpty(t *testing.T) {
	desired, changes, err := planRenderers(&Config{}, nil)
	if err != nil {
		t.Fatalf("plan renderers: %v", err)
	}

	if desired != nil {
		t.Errorf("got the spec %+v for an empty configuration, want nil",
			desired)
	}

	if len(changes) != 0 {
		t.Errorf("got %d changes, want none", len(changes))
	}
}

func TestPlanRenderersSpec(t *testing.T) {
	desired, changes, err := planRenderers(rendererTestConfig(), nil)
	if err != nil {
		t.Fatalf("plan renderers: %v", err)
	}

	if desired == nil {
		t.Fatal("no desired spec")
	}

	if desired.ImageVariant != DefaultImageVariant {
		t.Errorf("image variant not carried: %q", desired.ImageVariant)
	}

	// Declaration order is information: where two renderers answer for one
	// block, the first one in this order wins.
	names := make([]string, len(desired.Renderers))
	for i, r := range desired.Renderers {
		names[i] = r.Name
	}

	if !slices.Equal(names, []string{"factbox", "chart"}) {
		t.Errorf("got the order %v, want the declaration order", names)
	}

	// The script content travels with the generation, not the path.
	if desired.Renderers[0].Script != "export function render() {}" {
		t.Errorf("script not carried: %q", desired.Renderers[0].Script)
	}

	// The settings and both renderers, against an empty deployment.
	if len(changes) != 3 {
		t.Fatalf("got %d changes, want 3: %v", len(changes),
			describeChanges(changes))
	}

	for _, c := range changes {
		op, message := c.Describe()
		if op != distconf.OpAdd {
			t.Errorf("got the op %q for %q, want an addition",
				op, message)
		}
	}
}

// The plan line carries a hash of the script rather than the script: an
// escaped script reads as one unreadable line, and the change to it gets
// its own diff.
func TestPlanRenderersScriptDiff(t *testing.T) {
	active, _, err := planRenderers(rendererTestConfig(), nil)
	if err != nil {
		t.Fatalf("plan the active side: %v", err)
	}

	conf := rendererTestConfig()
	conf.Renderers[0].Script = "export function render() { return null }"

	_, changes, err := planRenderers(conf, active)
	if err != nil {
		t.Fatalf("plan renderers: %v", err)
	}

	if len(changes) != 1 {
		t.Fatalf("got %d changes, want 1: %v",
			len(changes), describeChanges(changes))
	}

	op, message := changes[0].Describe()

	if op != distconf.OpUpdate {
		t.Errorf("got the op %q, want an update", op)
	}

	if !strings.Contains(message, "script_sha256") {
		t.Errorf("the change does not name the script hash: %s", message)
	}

	if strings.Contains(message, `\n`) {
		t.Errorf("the change carries an escaped script: %s", message)
	}

	if !strings.Contains(message, "return null") {
		t.Errorf("the change does not diff the script: %s", message)
	}
}

// Moving a renderer is a change even when nothing about the renderer moved
// with it: the order decides which of two renderers answering for one block
// wins.
func TestPlanRenderersReorder(t *testing.T) {
	active, _, err := planRenderers(rendererTestConfig(), nil)
	if err != nil {
		t.Fatalf("plan the active side: %v", err)
	}

	conf := rendererTestConfig()
	conf.Renderers[0], conf.Renderers[1] = conf.Renderers[1], conf.Renderers[0]

	_, changes, err := planRenderers(conf, active)
	if err != nil {
		t.Fatalf("plan renderers: %v", err)
	}

	if len(changes) != 2 {
		t.Fatalf("got %d changes for a reorder, want 2: %v",
			len(changes), describeChanges(changes))
	}
}

// An unchanged configuration is no change at all. It is the property the
// defaults are resolved for: a diff no apply can settle registers a new
// generation on every run.
func TestPlanRenderersUnchanged(t *testing.T) {
	active, _, err := planRenderers(rendererTestConfig(), nil)
	if err != nil {
		t.Fatalf("plan the active side: %v", err)
	}

	_, changes, err := planRenderers(rendererTestConfig(), active)
	if err != nil {
		t.Fatalf("plan renderers: %v", err)
	}

	if len(changes) != 0 {
		t.Errorf("got %d changes for an unchanged configuration: %v",
			len(changes), describeChanges(changes))
	}
}

func TestPlanRenderersRemoval(t *testing.T) {
	active, _, err := planRenderers(rendererTestConfig(), nil)
	if err != nil {
		t.Fatalf("plan the active side: %v", err)
	}

	conf := rendererTestConfig()
	conf.Renderers = conf.Renderers[:1]

	_, changes, err := planRenderers(conf, active)
	if err != nil {
		t.Fatalf("plan renderers: %v", err)
	}

	if len(changes) != 1 {
		t.Fatalf("got %d changes, want 1: %v",
			len(changes), describeChanges(changes))
	}

	op, message := changes[0].Describe()

	if op != distconf.OpRemove || !strings.Contains(message, `renderer "chart"`) {
		t.Errorf("unexpected change: %s %s", op, message)
	}
}

// The warnings are the configurations that are valid and probably not what
// somebody meant. A renderer scoped to a type nothing configures never
// runs, and a policy that allows attributes on an element it strips reads
// as permitting something it does not.
func TestPlanRenderersWarnings(t *testing.T) {
	conf := rendererTestConfig()
	conf.Renderers[0].DocumentTypes = []string{"core/planning-item"}
	conf.Renderers[0].PolicyPreset = ""
	conf.Renderers[0].Policy = &RendererPolicyConfig{
		Elements:   []string{"p"},
		Attributes: map[string][]string{"aside": {"class"}},
	}
	conf.Renderers[1].AllowInsecure = true

	_, changes, err := planRenderers(conf, nil)
	if err != nil {
		t.Fatalf("plan renderers: %v", err)
	}

	var warnings []string

	for _, c := range changes {
		warnings = append(warnings, c.Warnings()...)
	}

	want := []string{
		"core/planning-item",
		"does not allow the element itself",
		"without TLS",
	}

	for _, part := range want {
		var found bool

		for _, w := range warnings {
			if strings.Contains(w, part) {
				found = true
			}
		}

		if !found {
			t.Errorf("no warning mentions %q: %v", part, warnings)
		}
	}
}

func entitlementTestConfig() *Config {
	return &Config{
		Entitlements: []EntitlementConfig{
			{
				Name: "print-content",
				Gates: []GateConfig{
					{DocumentType: "core/print-article"},
				},
			},
			{
				Name:        "preem",
				Description: "Premium tier.",
				Gates: []GateConfig{
					{
						DocumentType:  "core/planning-item",
						DeliveryField: "section",
						Values:        []string{"b", "a"},
					},
					{
						DocumentType:  "core/article",
						DeliveryField: "section",
						Values:        []string{"b", "a", "b"},
					},
				},
			},
		},
	}
}

// Neither the order of the entitlements, nor of a gate list, nor of a value
// list means anything, so the payload is canonical: the server stores what
// it was sent, and a reordering in the configuration must read back as the
// same thing.
func TestEntitlementsToRPCIsCanonical(t *testing.T) {
	got := entitlementsToRPC(
		entitlementSpecs(entitlementTestConfig().Entitlements))

	if len(got) != 2 {
		t.Fatalf("got %d entitlements, want 2", len(got))
	}

	if got[0].GetName() != "preem" || got[1].GetName() != "print-content" {
		t.Fatalf("got the entitlements in the order %q, %q",
			got[0].GetName(), got[1].GetName())
	}

	preem := got[0]

	if preem.GetDescription() != "Premium tier." {
		t.Errorf("got the description %q", preem.GetDescription())
	}

	var types []string

	for _, g := range preem.GetGates() {
		types = append(types, g.GetDocumentType())

		cond := g.GetCondition()

		if cond.GetDeliveryField() != "section" {
			t.Errorf("gate on %q names the field %q",
				g.GetDocumentType(), cond.GetDeliveryField())
		}

		if !slices.Equal(cond.GetValues(), []string{"a", "b"}) {
			t.Errorf("gate on %q has the values %v, want [a b]",
				g.GetDocumentType(), cond.GetValues())
		}
	}

	if !slices.Equal(types, []string{"core/article", "core/planning-item"}) {
		t.Errorf("got the gates in the order %v", types)
	}

	// A type gate has no condition at all: an empty one would read as a
	// condition on no field.
	if got[1].GetGates()[0].GetCondition() != nil {
		t.Errorf("the type gate carries a condition: %v",
			got[1].GetGates()[0].GetCondition())
	}

	if entitlementsToRPC(entitlementSpecs(nil)) != nil {
		t.Error("no entitlements is not sent as nil")
	}
}

func TestPlanEntitlements(t *testing.T) {
	active := entitlementsToRPC(
		entitlementSpecs(entitlementTestConfig().Entitlements))

	// The active generation stores them in some other order; that is
	// not a change.
	slices.Reverse(active)

	desired := entitlementTestConfig()

	// Reordered values and gates, and a changed value set.
	desired.Entitlements[1].Gates[1].Values = []string{"c", "a"}
	slices.Reverse(desired.Entitlements[1].Gates)

	// A removed and an added entitlement.
	desired.Entitlements[0] = EntitlementConfig{
		Name: "event-calendar",
		Gates: []GateConfig{
			{DocumentType: "core/event"},
		},
	}

	changes, err := planEntitlements(
		entitlementSpecs(desired.Entitlements), active)
	if err != nil {
		t.Fatalf("plan entitlements: %v", err)
	}

	described := describeChanges(changes)

	if len(described) != 3 {
		t.Fatalf("got %d changes, want 3: %v", len(described), described)
	}

	want := []string{
		`+ define entitlement "event-calendar":`,
		`~ update entitlement "preem":`,
		`- remove entitlement "print-content"`,
	}

	for i, prefix := range want {
		if !strings.HasPrefix(described[i], prefix) {
			t.Errorf("change %d is %q, want it to start with %q",
				i, described[i], prefix)
		}
	}

	if !diffLine(described[1], "+", `"c"`) ||
		!diffLine(described[1], "-", `"b"`) {
		t.Errorf("the update does not show the value change:\n%s",
			described[1])
	}

	if len(changes[2].Warnings()) != 1 {
		t.Errorf("the removal carries %d warnings, want 1",
			len(changes[2].Warnings()))
	}

	unchanged, err := planEntitlements(
		entitlementSpecs(entitlementTestConfig().Entitlements), active)
	if err != nil {
		t.Fatalf("plan unchanged entitlements: %v", err)
	}

	if len(unchanged) != 0 {
		t.Errorf("a reordered configuration reports changes: %v",
			describeChanges(unchanged))
	}
}

// An apply followed by a plan reports nothing for the entitlements either,
// and Execute hands back the registration's coverage report.
func TestApplyThenPlanEntitlements(t *testing.T) {
	ctx := context.Background()

	conf := entitlementTestConfig()

	coverage := []*distributionv1.GateCoverage{{
		Entitlement:     "preem",
		DocumentType:    "core/article",
		DeliveryField:   "section",
		IndexGeneration: "brave-otter",
	}}

	stub := stubConfiguration{reindexNeeded: coverage}
	clients := StaticClients{Configuration: &stub}

	plan, err := BuildPlan(ctx, &clients, conf, nil, "first")
	if err != nil {
		t.Fatalf("build the first plan: %v", err)
	}

	if len(plan.Changes) != 2 {
		t.Fatalf("got %d changes in the first plan, want 2: %v",
			len(plan.Changes), describeChanges(plan.Changes))
	}

	res, err := plan.Execute(ctx, &clients)
	if err != nil {
		t.Fatalf("execute the plan: %v", err)
	}

	if len(stub.registered.GetEntitlements()) != 2 {
		t.Errorf("the registration carried %d entitlements, want 2",
			len(stub.registered.GetEntitlements()))
	}

	if !reflect.DeepEqual(res.GetReindexNeeded(), coverage) {
		t.Errorf("got the coverage report %v", res.GetReindexNeeded())
	}

	if res.GetGeneration().GetId() != 1 {
		t.Errorf("got the generation %d", res.GetGeneration().GetId())
	}

	next, err := BuildPlan(ctx, &clients, conf, nil, "second")
	if err != nil {
		t.Fatalf("build the second plan: %v", err)
	}

	if next.HasChanges() {
		t.Errorf("the plan after the apply reports %d changes: %v",
			len(next.Changes), describeChanges(next.Changes))
	}
}

// diffLine reports whether a unified diff adds or removes, by op, a line
// holding the text.
func diffLine(diff string, op string, text string) bool {
	for line := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(line, op) &&
			strings.TrimSpace(strings.TrimPrefix(line, op)) == text {
			return true
		}
	}

	return false
}
