# Babel

Double-stack interior gateway protocol (RFC 6126) for wired and wireless mesh networks:
`router babel`, Babel interfaces, wired and wireless modes, split-horizon, radio frequency
diversity and channels, hello and update intervals, RTT-based cost, smoothing half-life, IPv4
and IPv6 redistribution.

## Scope

This pack owns the `router babel` block and the `babel ...` lines inside `interface` blocks.
The `interface` header and any `ip address` or `ipv6 address` belong to the skill body. A
protocol redistributed into Babel is configured by its own pack.

Out of this pack:

- Authentication: *babeld* implements RFC 6126, and neither `babeld.rst` nor `frr:10.5.0` has
  authentication commands.
- Route filtering and route-maps: `babeld.rst` has no `clicmd` for `distribute-list` or
  `ipv6 distribute-list` (even though `frr:10.5.0` accepts them), and although its
  `babel rxcost` note mentions route maps, `frr:10.5.0` rejects `route-map` on `redistribute`
  and offers no route-map command in `router babel`.
- Passive interfaces, VRF instances, and BFD bindings: neither `babeld.rst` nor `frr:10.5.0`
  has commands for them (`network <interface>` enables Babel only on the interfaces that should
  speak Babel, and local or external prefixes enter Babel via `redistribute`).
- Debugging commands (`debug babel <kind>`), which are operational diagnostics rather than
  persistent `frr.conf` configuration.

## Daemons

| Daemon | When |
|--------|------|
| `zebra` | Always: *zebra* must be running before *babeld* is invoked, and if *zebra* is restarted then *babeld* must be too |
| `babeld` | Always |
| `staticd` | Only if static routes are configured or redistributed into Babel |

A protocol redistributed into Babel runs the daemon its own pack names. Anything beyond this
table needs an explicit justification.

## Vocabulary

Use these terms with exactly these meanings, in config comments and in what is said about the
configuration.

| Term | Means | Not |
|------|-------|-----|
| double-stack | A single Babel instance able to perform routing for both IPv4 and IPv6 | two instances |
| Babel interface | An interface named in `network <interface>` under `router babel`, on which Babel is enabled | passive interface, area interface |
| wired interface | An interface carrying `babel wired`, enabling wired optimisations (`babel split-horizon`, `babel channel noninterfering`, and base receive cost 96 on `frr:10.5.0`) | ethernet-only link |
| wireless interface | The default interface mode (`babel wireless`), which disables wired optimisations and performs ETX link quality estimation | Wi-Fi-only link |
| split-horizon | The `babel split-horizon` optimisation, suitable only on symmetric and transitive (wired) networks | poison reverse, passive mode |
| diversity routing | Routing using radio frequency diversity (`babel diversity`, `babel diversity-factor`, `babel channel`) across wireless nodes | ECMP, load balancing |
| rxcost | The base receive cost (`babel rxcost`): ETX reception-cost multiplier on wireless interfaces (default 256) or cost advertised to neighbours on wired interfaces (default 96 on `frr:10.5.0`) | OSPF cost, route-map metric |
| RTT-based cost | Additional neighbour cost linear in `(rtt - rtt-min)` up to `max-rtt-penalty` at `rtt-max`, computed from timestamps enabled by `babel enable-timestamps` | BFD latency |
| hysteresis | Route-oscillation smoothing controlled by `babel smoothing-half-life` (default 4 s; `0` disables it) | dampening, hold-down |
| redistribution | Exporting routes of an address family (`ipv4` or `ipv6`) and kind (`connected`, `static`, `kernel`, or another protocol) into Babel via `redistribute` | `network` advertisement |

## Required Facts

An identity fact is never guessed; an operational preference may take a default. A fact the
request, or a file already read, gives is not asked.

### Always Ask

Each of these blocks the build while missing.

| Missing | Question | Why |
|---------|----------|-----|
| Babel interfaces | Which interfaces run Babel? | Babel is enabled per interface via `network <interface>`, and no interface speaks Babel until named |
| Interface medium | For each Babel interface, is it wired or wireless? | Wireless is the default (`no babel split-horizon`, ETX link quality estimation); wired interfaces need `babel wired` for wired optimisations, and changing the medium resets `split-horizon`, `channel`, and `rxcost` |

### Ask When the Request Implies It

Ask an item below ONLY if the request explicitly mentions that feature and omits a required
value, or when the router must originate routes into Babel and the request does not state which
ones. Otherwise keep the FRR defaults (no redistribution, wireless defaults on wireless links,
wired defaults on wired links, 4000 ms hello, 20000 ms update, 4 s smoothing half-life, no
diversity, no timestamps) and do NOT ask.

| Missing | Question |
|---------|----------|
| Redistributed routes | The request asks this router to originate routes into Babel without naming which: which address families (`ipv4`, `ipv6`) and route kinds (`connected`, `static`, `kernel`, or another protocol) should be redistributed? |
| Split-horizon | For a wired interface on a link that is not symmetric and transitive: should split-horizon be disabled (`no babel split-horizon`)? |
| Radio diversity | The request enables diversity routing: what `babel diversity-factor` (1 to 256; 128 or less on nodes with multiple independent radios) and which `babel channel` (`1` to `254`, `interfering`, or `noninterfering`) does each interface use? |
| Hello and update intervals | Which `babel hello-interval` and `babel update-interval` (20 to 655340 ms) does `<interface>` use? |
| RTT-based cost | The request asks for RTT-based cost on `<interface>`: what `babel rtt-min`, `babel rtt-max`, `babel max-rtt-penalty`, and `babel rtt-decay` apply, if different from the defaults (10 ms, 120 ms, 150, 42)? |
| Receive cost | The request explicitly asks to override the base receive cost of `<interface>`: what `babel rxcost` (1 to 65534) does it use? |
| Smoothing half-life | Does the wired network disable hysteresis (`babel smoothing-half-life 0`), or use another smoothing half-life (0 to 65534 s)? |
| Resend delay | The request explicitly asks to change the resend delay: what `babel resend-delay` (20 to 655340 ms) does it use? |

### Warn, Never Ask

Nothing. *babeld* implements RFC 6126 and has no authentication commands in `babeld.rst` or in
`frr:10.5.0` (see Scope).

### Never Ask

- FRR version: `frr version` is never written
- Router-id: *babeld* has no `router-id` command
- Interface IP addresses unless the request gives them: `network <interface>` takes the
  interface name, not a prefix, and no Babel line requires `ip address` or `ipv6 address`

### May Be Filled In

Nothing. No Babel line carries a local name, and a value with operational effect
(`hello-interval`, `update-interval`, `diversity-factor`, `channel`, `rxcost`, RTT parameters,
`smoothing-half-life`, `resend-delay`) is never filled in: without one in the request, its line
is not written and the FRR default holds.

### Question Form

One question per item, direct, with the reason attached.

```
For each Babel interface (`eth0`, `wlan0`), is it wired or wireless?
why: wireless is the default (`no babel split-horizon` and ETX link quality estimation), while
wired interfaces take `babel wired` for wired optimisations, and changing the wired/wireless
attribute resets `split-horizon`, `channel`, and `rxcost`.
```

Never ask in bulk ("send me the network details").

## Examples

Canonical shapes of `frr.conf`, one file each under `references/babel/examples/`. Read the one
closest to the request; copy its structure, never its values.

| File | Shape |
|------|-------|
| `references/babel/examples/babel-wired-core.md` | Wired dual-stack router: `babel wired` on two transit interfaces, hysteresis disabled (`babel smoothing-half-life 0`), originating IPv4 and IPv6 connected prefixes |
| `references/babel/examples/babel-wireless-mesh.md` | Multi-radio wireless mesh transit node: `babel diversity`, `babel diversity-factor 128`, numbered channels per radio, no redistribution |
| `references/babel/examples/babel-mixed-gateway.md` | Mixed wired and wireless gateway: tuned wired hello and update intervals on the backbone, wireless defaults on the mesh side, originating IPv4 static and IPv6 connected routes |
| `references/babel/examples/babel-rtt-overlay.md` | RTT-aware router over variable-latency wired links: `no babel split-horizon` on a non-transitive link, `babel enable-timestamps` with tuned RTT parameters, and RTT cost disabled (`babel max-rtt-penalty 0`) on a second link |
| `references/babel/examples/babel-rxcost-uplinks.md` | Wired router with two uplinks: explicit `babel rxcost` after `babel wired` on the backup uplink and kernel route redistribution for IPv4 and IPv6 |

## Verification Commands

What an operator runs to verify the configuration.

```
vtysh -c "show babel interface"
vtysh -c "show babel interface <interface>"
vtysh -c "show babel neighbor"
vtysh -c "show babel route"
vtysh -c "show babel parameters"
vtysh -c "show ip route babel"
vtysh -c "show ipv6 route babel"
```
