# Licensing

| What | Licence | Text |
|---|---|---|
| Refloat: the server, the command line, the web interface, the documentation, the examples, and every file not listed below | AGPL-3.0-only | [LICENSE](LICENSE) |
| Probe specs, everything in `probes/` | Apache-2.0 | [probes/LICENSE](probes/LICENSE) |
| Trial compose files adapted from other projects, in `examples/l4-trial/apps/` | AGPL-3.0-only, GPL-3.0-only for paperless; the parts taken from upstream keep their own licence | [examples/l4-trial/THIRD-PARTY.md](examples/l4-trial/THIRD-PARTY.md) |
| Third-party software shipped with Refloat | each its own | see [Third-party software](#third-party-software) |
| The Refloat name and logo | not licensed | see [Name and logo](#name-and-logo) |

Every source file names its licence in an SPDX line at the top.

## Using Refloat under the AGPL

You may run Refloat, for any purpose, study it, change it and share it.
Two obligations matter in practice:

- If you give someone a copy, modified or not, you give them the
  corresponding source under the AGPL too.
- If you modify Refloat and let others use it over a network, you offer
  those users the source of your version. The interface has a "Source
  code" link for this: set `REFLOAT_SOURCE_URL` to where your source is.

This summary is not the licence. [LICENSE](LICENSE) is.

## Additional permission: EPL-2.0 libraries

This is an additional permission under section 7 of the GNU AGPL
version 3. It applies to every part of Refloat that is under the AGPL.

> If you modify Refloat, or any covered work, by linking or combining it
> with elkjs, or with a modified version of elkjs, containing parts
> covered by the terms of the Eclipse Public License version 2.0, the
> licensors of Refloat grant you additional permission to convey the
> resulting work. The corresponding source for a non-source form of such
> a combination shall include the source code for the parts of elkjs
> used, as well as that of the covered work.

As section 7 provides, you may remove this permission from your own
copy.

## Commercial licences

A commercial licence is available for uses the AGPL does not suit, such
as offering a modified Refloat as a service without publishing the
changes, or shipping it inside a closed product. To ask for one, open an
issue at <https://github.com/aimd54/refloat/issues>. Issues are public:
leave confidential details out.

A commercial licence does not cover the third-party parts of the trial
compose files listed in
[examples/l4-trial/THIRD-PARTY.md](examples/l4-trial/THIRD-PARTY.md).

## Probe specs

The specs in `probes/` describe how to check that an application came
back from a restore. They are under Apache-2.0 so that any tool can use
them, and contributing one takes only a DCO sign-off
([CONTRIBUTING.md](CONTRIBUTING.md)).

## Name and logo

No licence in this repository covers the Refloat name or logo: neither
the AGPL nor Apache-2.0 grants trademark rights. The logo is the drawing
in `web/public/favicon.svg`, `web/src/components/Mark.vue` and
`docs/assets/mark-*.svg`. You may
say that your work is based on, or compatible with, Refloat. A modified
version that you distribute or offer to others needs its own name and
logo.

## Third-party software

The binary serves every licence text at `/licenses.txt`, linked from the
sign-in page and from Settings. The image also holds them in
`/usr/share/licenses/refloat`. In this repository:

- `web/dist/licenses/web.txt`: packages and fonts in the web interface;
- `third_party/go-modules.txt`: Go modules linked into the binary;
- `third_party/restic-kopia.txt` and `third_party/borg.txt`: the backup
  tools in the image. Refloat runs them as separate programs.

elkjs, which lays out the graph view, is offered as "EPL-2.0 OR
GPL-3.0-or-later". Refloat uses it under GPL-3.0-or-later, because
EPL-2.0 alone does not combine with the AGPL. Some code compiled into it
comes from projects that offer EPL-2.0 only, which is what the
[additional permission](#additional-permission-epl-20-libraries) above
is for. A commercial build, which is not under the AGPL, would use the
EPL-2.0 option.

## Copyright

Copyright is held by the Refloat Authors: the maintainer and the
contributors, who keep the copyright in their work. Contributions are
accepted in `probes/` only, for now ([CONTRIBUTING.md](CONTRIBUTING.md)).
