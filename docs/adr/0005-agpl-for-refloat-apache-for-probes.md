# ADR-0005: AGPL-3.0-only for Refloat, Apache-2.0 for probe specs

- Status: accepted
- Date: 2026-12-30
- Deciders: aimd54

## Context

The design document planned for Apache-2.0, because the CNCF Sandbox
requires that licence and joining it was the goal for v1.0. That plan is
dropped. The goal is now to sell commercial
licences beside a public one.

Apache-2.0 works against that goal. Anyone may offer a modified Refloat
as a service and keep the changes, and nobody needs a commercial licence
for something the public licence already allows.

Facts checked on 2026-12-29:

- The code has a single author, apart from Dependabot's version bumps, so
  its licence can be chosen without asking anyone else.
- The Go modules linked into the binary are under permissive licences
  (MIT, BSD, ISC, Apache-2.0), which combine with the AGPL.
- elkjs, bundled in the web interface, is offered as "EPL-2.0 OR
  GPL-3.0-or-later". Its published file also has code from the Eclipse
  Modeling Framework compiled in, and its build uses Eclipse Xtext's
  runtime library. Both projects declare EPL-2.0 with no GPL option.

## Decision

- Refloat is under AGPL-3.0-only. Whoever lets others use a modified
  version over a network must offer them its source.
- `probes/` is under Apache-2.0, with its own licence file, so probe
  specs can be reused and contributed without conditions.
- Commercial licences are sold beside the AGPL.
- Issues are welcome on any part. Pull requests are accepted in `probes/`
  only, with a DCO sign-off. Changes to the rest are not accepted for
  now: an issue that describes the change takes their place.
- elkjs is used under its GPL-3.0-or-later option. An additional
  permission under section 7 of the AGPL, in LICENSING.md, allows the
  combination with the EPL-2.0 code compiled into it. A commercial build
  would use the EPL-2.0 option.
- Every source file declares its licence in an SPDX line, checked by a
  test. Third-party licence texts ship with the binary and the image,
  and the interface links to the source of the running build.

## Alternatives

- **Apache-2.0 for everything.** The widest adoption, and no way to sell a
  licence for the same code.
- **AGPL-3.0-or-later.** It would let recipients choose terms that are
  not written yet.
- **A source-available licence** (BUSL, SSPL). Protects a hosted service
  more strongly, but is not open source, which costs trust and
  distribution among self-hosters.
- **Outside code under the DCO alone.** Simpler for contributors, but the
  first such change would end the right to sell commercial licences.
- **A contributor licence agreement.** It would keep that right and open
  the whole code base to contributions. It needs a legal review first, and
  is a hurdle for contributors.
- **Copyright assignment.** Stronger than a licence, and asks more of a
  contributor than this needs.

## Consequences

- The CNCF Sandbox is out of reach, and some companies forbid AGPL
  software internally.
- Fixes from outside `probes/` arrive as descriptions, and the maintainer
  writes the code. That costs contributors credit and the project some
  help.
- The additional permission settles the EPL-2.0 code inside elkjs from
  the AGPL's side. No lawyer has reviewed its wording. If it proves
  insufficient, the way out is another layout library.
- Each new dependency has to be compatible with the AGPL, and usable in
  a commercial build. The web build refuses a licence it does not know;
  Go modules are checked by reading the change in
  `third_party/go-modules.txt`.
- Revisit if commercial licensing is abandoned, or when someone offers a
  substantial change outside `probes/`.
