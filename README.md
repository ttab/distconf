# distconf

`distconf` is the operator-facing CLI for configuring Elephant services. It
keeps a running service's configuration in sync with a source-controlled
directory of HCL files, so every change to a production environment comes from
a reviewed commit rather than a hand-made RPC call.

Two services are supported so far: [Elephant
distribution](https://github.com/ttab/elephant-distribution) and [Elephant
live](https://github.com/ttab/elephant-live).

The repository is both a library (`github.com/ttab/distconf` — shared config
parsing and schema plan machinery, with service-specific packages
`distconf/distribution` and `distconf/live`) and the `distconf` binary
(`cmd/distconf`).

## Installation

Binaries for Linux, macOS and Windows are attached to each
[release](https://github.com/ttab/distconf/releases). To build from source:

```
go install github.com/ttab/distconf/cmd/distconf@latest
```

## Configuration directory

A configuration directory contains any number of `.hcl` files, all merged into
one configuration, plus a `schema.lock.json` lockfile pinning the content hash
of every schema currently committed. Splitting blocks across files is purely
organisational — `document` blocks can live in `article.hcl` and
`taxonomy.hcl`, and both are read.

Every configuration directory identifies the service it configures with a
**`configuration`** block, declared exactly once (conventionally in
`main.hcl`):

```hcl
configuration {
  service = "distribution"
  version = 1
}
```

`service` selects which service `apply` talks to and which blocks are valid in
the directory; `version` is the configuration format version (currently `1`).

**`schema_set`** blocks are common to all services. They point at named
revisor schemas and the version expected for each:

```hcl
schema_set "public" {
  version    = "v0.0.4"
  repository = "https://github.com/ttab/dist-revisorschemas.git"
  schemas    = ["se.ecms.dist", "se.ecms.dist.planning", "se.tt.dist"]
}
```

### Distribution (`service = "distribution"`)

* **`document`** blocks describe per-type configuration: a transform script
  (either inline via `transform_script` or from a file via `transform_file` —
  the two are mutually exclusive), plus the type's `bounded_collection`,
  `variants`, `embeddings` and `anchor` settings and an optional `index`
  block.

  ```hcl
  document "core/article" {
    transform_file = "article.ts"
    embeddings     = true
  }

  document "core/section" {}
  ```

  `embeddings` turns on semantic indexing for the type: its documents are
  chunked and embedded, and it can be searched and subscribed to by vector.
  It needs a deployment with an embedding sidecar, and it only takes effect
  for indexes created after it is applied — the vector field cannot be added
  to an index that already exists, so switching it on for a type that is
  already indexed takes a new index generation.

  `anchor` decides how the type is partitioned across the search indexes,
  and nothing else — it is independent of `embeddings`. Leave it out for a
  non-temporal type (one unpartitioned index per language, never archived);
  `first_published` partitions news content by when it was first
  distributed, which is immutable, so a document never moves between
  partitions; `time_expressions` partitions by dates read out of the
  document itself, for content that is *about* a date rather than published
  on one, and everything from the current partition onwards shares one index.

  ```hcl
  document "core/planning-item" {
    anchor = "time_expressions"

    time_expression {
      expression = ".meta(type='core/planning-item').data{start_date:date}"
    }
  }
  ```

  `time_expression` blocks are newsdoc value-extractor expressions, with an
  optional `layout` and `timezone`. The `time_expressions` anchor requires at
  least one and every other anchor refuses them, because both mismatches are
  otherwise silent: a forward-anchored type with no expressions falls back to
  anchoring on first-published, and expressions under any other anchor are
  read by nothing.

  **Set `timezone` only for wall-clock timestamps that carry no offset**, the
  `"2006-01-02 15:04"` kind of value. Leave it off for a date-only value:
  partitions are cut in UTC, so reading a bare date as UTC keeps it on the
  day it says, while reading it in a zone east of UTC moves it back a day —
  and on a partition boundary, back a whole partition.

  Like `embeddings`, `anchor` only shapes indexes that don't exist yet, so
  changing it for a type that is already indexed takes a new index
  generation.

  An `index` block tunes how a partitioned type's search indexes are laid
  out, tiered and kept. Every setting is optional and the defaults suit
  editorial content — yearly partitions, the previous year kept local, a
  90-day `tier=recent` window, one shard, kept for ever — so articles,
  planning and events need no block. A type that behaves differently says
  so:

  ```hcl
  document "tt/rss-item" {
    anchor     = "first_published"
    embeddings = true

    index {
      partition = "month"   # month, quarter or year (the default)
      grace     = "14d"     # how long a closed partition stays local
      archive   = "none"    # snapshot (the default) or none
      retention = "2y"      # forever (the default) or a calendar length
    }
  }
  ```

  The other settings are `recent` (the `tier=recent` window, at most
  `grace`), `rollup` (how long after a year ends its month or quarter
  partitions are rolled into one, or `never`), `shards` and
  `archive_vectors` (`inline` or `on_disk`). Lengths are a whole number
  followed by `d`, `m` or `y`. A type without an anchor takes only `shards`,
  `archive_vectors` and `retention = "forever"`. distconf checks the grammar
  locally; the service refuses the rest at registration, naming the type and
  the setting — a `grace` under three days, a `recent` longer than the
  grace, a `retention` shorter than it, a `rollup` where nothing is rolled
  up. The settings, their defaults and worked examples are in
  [elephant-distribution's `docs/distribution-index.md` §4.6](https://github.com/ttab/elephant-distribution/blob/main/docs/distribution-index.md#46-per-type-index-settings).

  **`partition` is layout, and an `apply` does not move it.** The active
  index generation keeps the layout it was built with; `apply` reports the
  difference (an "Index layout changed" note, and `layout_changes` under
  `--json`), and it takes effect when a new index generation is created,
  caught up and activated. Every other setting applies on activation. The
  plan shows a changed block as an `index:` line.

  `facet` blocks declare the values the daily views —
  `Content.ListPublishedVersions` and `Content.ListPlannedVersions` — can
  narrow on. The label is the facet name a request filters by, the
  expression is a newsdoc value extractor, and several blocks may share a
  name so their values are unioned.

  ```hcl
  document "core/article" {
    facet "section" {
      expression = ".links(rel='section')@{uuid}"
    }
  }
  ```

  Facets are extracted **when a version is stored**, not at query time, so
  two things follow. A facet only narrows content published after it was
  applied — adding one to a type that already has content means backfilling
  the rest. And the narrowing is per version: an article that was in Sport
  at 08:00 and moved out in v3 is still in Sport's published day at 08:00,
  which is what a publication log should say.

  **The values should be document UUIDs, not labels.** A facet filter
  matches exactly, with no analysis or case folding, so `section = "sport"`
  matches nothing at all. A section is a `core/section` document; the
  client filters by the UUIDs it already holds and resolves display names
  itself. An expression is needed per type because a section is not in the
  same place in every one of them.

  `delivery_field` blocks declare the type's contribution to the
  deployment's delivery-field vocabulary: the names a delivery rule may
  reference, and how each one is read out of a document of this type. The
  label is the name, `kind` is one of `keyword`, `number`, `text` or `geo`,
  `expression` is a newsdoc value extractor, and `description` is the text
  an editor shows beside the name.

  ```hcl
  document "core/article" {
    delivery_field "section" {
      kind        = "keyword"
      expression  = ".links(rel='section')@{uuid}"
      description = "The section the content was published in."
    }
  }
  ```

  **A name means one field deployment-wide.** Several types declare it,
  each with the expression that finds it there, because a section is not in
  the same place in an article and in a planning item — but the kind and
  the description have to agree, or the name means two things and a rule
  written against one of them silently under-delivers against the other.
  The service refuses the disagreement when the generation is registered;
  distconf catches the kind and a type contradicting itself.

  **A field only some of a subscription's types declare is a no-match on
  the rest**, silently, because an absent key is a no-match by definition.
  That is a property of what the types carry rather than a mistake — only a
  planning item has a `rel="place"` link — so `Subscriptions.GetDeliveryFields`
  reports which types declare each field, for an editor to warn with.

  Like facets, they are extracted **when a version is stored**, so a field
  only reaches content published after it was applied. Unlike a facet that
  is not a gap to backfill: a delivery rule runs at the head of the log.

  The kind decides what a rule can do with the field: `keyword` is an exact
  value matched against a set, with no analysis and no case folding;
  `number` is a decimal matched by range; `text` is a bounded extract
  matched by substring, phrase or prefix — not the document body, which the
  delivery matcher never reads; `geo` is a `"latitude,longitude"` pair in
  decimal degrees matched against a circle. A value that cannot be read as
  its kind is dropped rather than stored as text.

* **`renditions`** blocks — one per asset kind — declare the delivery-time
  rendition configuration: `default_variants`, `default_extension`, and
  ordered `source` blocks that match asset references by block type, link rel
  and link type, and an anchored `uri_pattern` with exactly one capture group
  extracting the asset ID. Sources are evaluated in order; the first match
  wins. For the `image` kind `block_types` and `link_rel` are optional,
  defaulting to `core/image`/`image`. A kind may only be declared once across
  the whole directory.

  ```hcl
  renditions "image" {
    default_variants  = ["thumbnail", "preview", "hires"]
    default_extension = "jpg"

    source "tt-archive" {
      namespace   = "mm"
      link_types  = ["tt/picture", "tt/graphic"]
      uri_pattern = "^https?://tt\\.se/media/image/sdl([A-Za-z0-9._-]+)$"
    }
  }
  ```

  A source's optional `owners` restricts it to documents owned by one of the
  named sync or ingest sources, which is how one generation resolves the same
  link against a different asset namespace per owner. The owner is read at
  delivery, so a document whose ownership is handed over switches namespace
  with it, and a document with no recorded owner is owned by the primary sync
  source, which is named `editorial-ecms` (`distconf distribution sync
  sources` lists the sync sources by name). Leaving `owners` out matches
  every document. The names are not
  checked against the deployment: a source naming an owner that does not
  exist yet matches nothing until it does. They are a set, so their order is
  not a change, while an empty or repeated name is refused.

  ```hcl
  renditions "image" {
    source "repo" {
      namespace   = "repo"
      uri_pattern = "^core://image/([0-9a-f-]+)$"
      owners      = ["editorial-ecms"]
    }

    source "erepo" {
      namespace   = "erepo"
      uri_pattern = "^core://image/([0-9a-f-]+)$"
      owners      = ["emergency-ecms"]
    }
  }
  ```

* **`html_rendering`** configures the delivery-time HTML rendering of
  documents: `image_variant` is the rendition variant the fragment's images
  link to (default `preview`), and `document_types` is the list of types
  that render HTML at all. The block may only be declared once across the
  whole directory.

  **The type list is an opt-in, not a narrowing.** No types at all means no
  type renders HTML, and leaving the block out — with no `renderer` block
  either — registers no HTML rendering configuration at all: a deployment
  that has never thought about HTML delivers none of it, rather than a body
  fragment of every planning item it happens to configure.

  ```hcl
  html_rendering {
    image_variant  = "preview"
    document_types = ["core/article"]
  }
  ```

  The variant is service-level by construction: a fragment is rendered once
  and cached, so a request cannot pick a variant of its own.

* **`renderer`** blocks register HTML renderer extensions. `kind` is `js`
  (a script from `script_file`, resolved relative to the configuration
  directory) or `remote` (an endpoint at `url`); the two sources are
  mutually exclusive. The renderer is invoked for documents in its
  `document_types` — none at all means every type — in which some top-level
  block matches one of its `trigger` blocks; no triggers at all means it is
  always invoked for those types. Everything it returns is sanitized against
  its `policy` or `policy_preset` (`strict` or `rich-text`), exactly one of
  which is required. `revision` busts the render cache and defaults to 1.
  Names must match `^[a-z0-9][a-z0-9_-]*$`, because a remote renderer's
  shared secret is read from `REMOTE_SECRET_<NAME>`, and a name may only be
  declared once across the directory.

  ```hcl
  renderer "factbox" {
    kind        = "js"
    revision    = 1
    script_file = "factbox-render.js"

    trigger {
      block_types = ["core/factbox"]
    }

    policy {
      elements    = ["aside", "h4", "p", "em", "strong", "a"]
      attributes  = { a = ["href"] }
      url_schemes = ["https"]
    }
  }
  ```

  **A trigger is an invocation condition, not a claim on blocks.** Every
  invoked renderer gets one call carrying the whole document, whose
  top-level blocks are addressed by id, and answers for whichever of them it
  likes — the triggers only decided that it was called. Only top-level
  blocks are addressable: a renderer that wants to change something inside a
  factbox renders the factbox. Anything no renderer answered for goes to the
  service's built-in renderers.

  **The order of the blocks is information.** Two renderers may answer for
  the same block, and the first one in declaration order wins; insertions are
  applied in that order too. A renderer that fails — a timeout, an
  exception, a response that does not verify — contributes nothing at all:
  the blocks it would have answered for fall back to the built-ins and the
  delivery goes out regardless.

  A remote renderer's endpoint must be `https` unless it sets
  `allow_insecure`, which leaves the shared secret as the only protection
  the channel has. There is no forbidden-address check: renderer URLs are
  operator-configured, and an in-cluster renderer on a private address is
  the expected deployment. `circuit_breaker` bounds what a failing renderer
  costs — `timeout` (default `1s`), `failure_threshold` (5),
  `open_duration` (`30s`) and `max_in_flight` (4) — and a `js` renderer
  reads the timeout and nothing else, so the other three are refused there.

  **Bump `revision` whenever a remote renderer's output changes.** The
  render cache is keyed on the configuration that affects output, and an
  endpoint that starts answering differently has not changed its
  configuration at all.

* **`entitlement`** blocks declare product tiers: content an organisation
  only sees once it has been granted the entitlement by name. The label is
  the name, which must match `^[a-z0-9][a-z0-9_-]*$` and may only be declared
  once across the directory, `description` is optional, and each `gate`
  block hides documents of the type in its label — all of them, or with
  `delivery_field` and `values` only those whose field carries any of the
  values. An entitlement needs at least one gate, and gates a type at most
  once.

  ```hcl
  entitlement "preem" {
    description = "Premium tier."

    gate "core/article" {
      delivery_field = "section"
      values         = ["<premium section uuid>"]
    }
  }

  entitlement "print-content" {
    description = "Print edition content."
    gate "core/print-article" {}
  }
  ```

  The configuration says what an entitlement hides; **who holds it is a
  grant**, made with `distconf distribution entitlement grant` and in effect
  immediately. A document that the gates of several entitlements match
  requires all of them. Gates are evaluated when content is read or
  delivered, never stamped on what is stored, so changing one is an
  activation and not a rewrite.

  **A field gate's field has to be declared on the gated type twice**: as a
  `keyword` delivery field and as a facet of the same name with the same
  expression, because the service reads it from both — the delivery-field
  row on the hot paths, the facet in the daily views. The service refuses a
  gate where it is not, and a gate on a type no `document` block configures,
  when the generation is registered. The values are matched exactly, so a
  section is its `core/section` document's UUID, never its name.

  **A new field gate on existing content may need a re-index** before search
  follows it: see [How `apply` works](#how-apply-works).

`distribution/testdata/config-example/` is a complete, working example of
such a directory.

### Live (`service = "live"`)

* **`post_type`** blocks declare the document types the live service accepts
  as post content. Every type must be declared by one of the schemas, and a
  type may only be declared once across the whole directory.

  ```hcl
  post_type "core/live-post" {}
  ```

`live/testdata/config-example/` is a complete, working example.

## Commands

* **`distconf configure --env <name>`** — sets up OIDC credentials and the
  service base URLs for an environment. All server-facing commands then take
  `--env` to select which environment to talk to. Non-interactive use can
  supply `--client-id` / `--client-secret` (or `CLIENT_ID` / `CLIENT_SECRET`)
  instead. The CLI requests the `dist_admin` scope for distribution commands
  and `liveblog_admin` for live commands.

* **`distconf update [--dir .]`** — re-resolves the schemas referenced by the
  configuration (fetching them from each schema set's git repository) and
  writes a fresh `schema.lock.json`.

* **`distconf apply [--dir .] [--description "…"]`** — loads the lockfile,
  schemas and service configuration, calls `GetActiveConfigGeneration` on the
  service named by the `configuration` block to fetch its current state,
  prints a coloured diff, and on confirmation calls
  `RegisterConfigGeneration` with `activate = true`. The output reports the
  new generation's ID, and any field gate search cannot yet enforce (see
  [How `apply` works](#how-apply-works)). `--yes` skips the confirmation and
  `--json` prints the outcome as JSON on the last line, with the uncovered
  gates under `reindex_needed`.

* **`distconf distribution sync start|stop|status [--source <name>]`** —
  resumes, pauses, or inspects the sync worker of one of the repositories the
  distribution service follows; without `--source`, the primary's. `status`
  prints the source reported on, the desired state, the state the worker
  reports, its position in that repository's eventlog, and whether it has
  caught up.

  A named source is checked against the server, since a server that predates
  per-source sync control ignores `--source` and acts on the primary. Each
  command first asks for the source's status and refuses when the answer is
  not about that source, before `start` or `stop` sends anything; `start`
  and `stop` then read the status again and report an error if the desired
  state did not change, which happens when the write reached an older pod
  during a rolling deploy and may have changed the primary instead.

* **`distconf distribution sync sources list`** — lists the sync sources the
  deployment's process configuration declares, the primary first, each with
  its handover status (the status name that hands a document's ownership over
  to the primary), its worker's desired and current state, its position and
  whether it has caught up. Takes `--json`.

* **`distconf distribution generation list|create|wait|activate|delete`** —
  manages the distribution service's *index* generations: one complete set of
  search indexes, under one prefix, on one cluster, with an eventlog cursor of
  its own. This is how the index is rebuilt from scratch after a mapping
  change that cannot be applied in place, how an OpenSearch upgrade is done,
  and how a lost cluster is recovered from.

  `list` is the catch-up view — every generation with the eventlog position
  its indexer has reached, its lag, and the head of the log — and takes
  `--json`. `create` registers a generation and starts building it in the
  background while the active one keeps serving; it is additive and changes
  nothing about what is being delivered. `wait` polls until the generation is
  within `--max-lag` (10, matching the service's activation gate) of the head.
  `activate` switches search, calibration and subscription matching over, and
  prints the position subscription matching was handed over at. `delete`
  removes an inactive generation, its indexes and its snapshots.

  A generation reports position 0 and full lag while it drains the archive,
  which is the first phase of every rebuild and can take a long time. That is
  not a stall — the indexer stores no position until it starts tailing the
  log.

* **`distconf distribution entitlement grant|revoke|list`** — manages which
  organisations hold which entitlements. `grant <org> <entitlement>` and
  `revoke <org> <entitlement>` take effect immediately on every surface: a
  revocation refuses the next read and drops the organisation's queued
  pushes, erasure deletion markers excepted. The organisation is the `org`
  claim of its callers' tokens. Granting is idempotent, and so is revoking a
  grant that does not exist; `revoke` asks first unless given `--yes`.
  `list` takes `--org` and `--entitlement` to narrow it, and all three take
  `--json`.

  The entitlement is not checked against the configuration: a grant of one
  the active generation does not define is kept and does nothing until a
  generation that defines it is activated, so grants can be put in place
  before the gate that needs them. `grant` says so when it happens, and
  `list` shows it in the `DEFINED` column — a misspelled name looks exactly
  like it.

* **`distconf distribution ingest-source register|suspend|resume|list|add-writer|remove-writer`**
  — manages the sources producers write content as through the distribution
  ingest API. Like grants, sources and their writers are written straight to
  the service and in effect immediately; they are not part of `apply`.

  `register <source>` registers a source. Its name is carried by every event
  the source writes, permanently, so it names the pipeline rather than the
  client writing it; a name a sync source or an import already uses is
  refused. Registering is idempotent. `suspend <source>` refuses the source's
  writes from the next call until `resume <source>`; producers back off and
  retry, so nothing is lost, and `suspend` asks first unless given `--yes`.

  `add-writer <source> <client>` lets a client write as the source, and
  `remove-writer <source> <client>` unbinds it, from its next call rather than
  when its token expires; `remove-writer` asks first unless given `--yes`. The
  client is given as its client id, sent as `core://application/<client id>`,
  or as that subject in full; any other subject is refused, as the service
  would. A writer also needs the `dist_ingest` scope from the identity
  provider. `list` prints each source with its writers, one row per writer.
  Every subcommand takes `--json`.

* **`distconf version`** — prints the binary version.

## How `apply` works

Service configuration is versioned server-side in atomic snapshots called
**config generations**. A generation pins a set of schemas (each
`(name, version)`) plus the service-specific configuration (per-type
configurations and renditions for distribution, post types for live), and
exactly one generation is active at a time. A single `apply` run turns the
configuration directory into exactly one new generation, so rolling back is a
matter of activating the previous generation by ID — the old schemas and
configuration are all still stored.

The diff `apply` prints is display-only; nothing is mutated until you confirm,
and then the whole generation is registered and activated in one call:

```
+ add schema se.tt.dist@v0.0.4
~ upgrade schema se.ecms.dist v0.0.3 => v0.0.4
~ update transform script for "core/article":
  --- current
  +++ wanted
  …
+ configure "image" renditions:
  { … }
- remove type configuration for "core/author"
```

`apply` refuses to build a plan for a `document` or `post_type` block whose
type isn't declared by any schema in the set, which catches typos and types
that were dropped from a schema upgrade.

For distribution it also **warns** when a rendition source matches a block
type for which no schema in the generation declares a `rel:"rendition"` link.
Delivered documents would then carry rendition links the consumer's copy of
the schemas rejects — the configuration is accepted, but the warning is worth
acting on. Removing an `entitlement` block warns too: its gates lift, while
its grants are kept.

After a distribution apply, distconf prints the **re-index report** the
registration returns: every field gate whose delivery field the active
*index* generation was not built with. The search index holds a document's
delivery fields as they were when it was indexed, so a gate on a field
declared after a document was indexed cannot exclude it inside the query.
The service drops such a document from the hits afterwards, so nothing of it
is returned, but a page can come back short; its body is refused on every
surface regardless, and the eventlog and the daily views go on listing it.
The report is not a failure — the generation is active either way. The remedy
is a new index generation created under the configuration that declares the
field (`distconf distribution generation create`, `wait`, `activate`).
The new generation's bootstrap projects archived documents from their bodies
under the active configuration, so it needs no re-materialization afterwards;
re-materializing partitions alone is not the remedy, since it leaves recent,
unarchived content as it was.

## Changing a schema

Schema identity is `(name, version)` and stored specs are **immutable**
server-side. Editing a schema's content therefore requires **bumping its
version**: re-tagging the same version with different content will not take
effect, because re-registering an existing `(name, version)` with a changed
spec is rejected and any instance that already stored the old spec keeps
serving it. The flow is:

1. Edit and tag a new release of the schema repository.
2. Bump `version` in the `schema_set` block.
3. `distconf update` to re-resolve and rewrite `schema.lock.json`.
4. `distconf apply` to roll and activate a new generation.

> **Operator note.** revisor's prune step removes anything the active schemas
> don't declare, and only errors when a document can't be pruned to a valid
> state at all. A schema/content mismatch therefore shows up as **blocks
> quietly dropped from distributed documents**, never as a failed ingest. If
> images or other blocks are disappearing downstream, suspect the active
> schema set first.

## Library use

The service packages parse configuration directories and build plans;
`BuildPlan` diffs a configuration against a server's active generation and
returns the payload that would replace it:

```go
import "github.com/ttab/distconf/distribution"

conf, err := distribution.ReadConfigFromDirectory(dir)
plan, err := distribution.BuildPlan(ctx, clients, conf, schemas, description)
gen, err := plan.Execute(ctx, clients)
```

The `live` package mirrors the same API for the live service.

`WithSchemasDir` loads the schemas named by each `schema_set` from a local
directory (`{dir}/{name}.json`) instead of fetching them from the configured
repository, which is useful when developing schemas locally or in tests that
must not touch the network.

The root `distconf` package holds what is shared between services: the
`configuration` block, schema set loading and lockfile handling, and the
schema part of plan building.

## Development

```
go test ./...
golangci-lint run
```
