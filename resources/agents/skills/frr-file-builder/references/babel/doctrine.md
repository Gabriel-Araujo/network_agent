# Babel Doctrine

Default posture is opt-in: Babel runs only on the interfaces the request names, keeps
wireless-safe defaults on interfaces not explicitly declared wired, originates routes only via
`redistribute` lines the request asks for, and changes a timer, cost, or threshold only with
the value the request gives. Each rule below is met, not applicable for a stated reason, or a
regression. The Source column names the `.rst` section that carries the command or the
behaviour the rule rests on. A behaviour the corpus does not state, proved on a live
`frr:10.5.0`, says so.

## Interface Policy

What every Babel configuration carries, whatever else the request asks for.

| Rule | Source |
|------|--------|
| `network <interface>` under `router babel` only for each interface the request names to run Babel on, and for no other interface: `network` enables Babel on the given interface, and on `frr:10.5.0` it runs neighbor discovery and transit forwarding without originating local prefixes | babeld › Babel configuration |
| One `router babel` instance carries both IPv4 and IPv6: Babel is a double-stack routing protocol | babeld › Babel; babeld › Babel configuration |
| `babel wired` on every interface the request declares wired; wireless interfaces keep the default wireless mode, or write `babel wireless` explicitly when showing the medium in an `interface` block (for example alongside interface options or on a mixed wired/wireless router). Specifying `wireless` is always correct, whereas `wired` enables optimisations that are only correct on wired interfaces | babeld › Babel configuration |
| Place `babel wired` or `babel wireless` before `babel split-horizon`, `babel channel`, or `babel rxcost` in the same `interface` block: changing the wired/wireless status resets all three, and on `frr:10.5.0` a `babel wired` line loaded after them overwrites them back to the wired defaults (`split-horizon` on, `channel noninterfering`, `rxcost 96`) | babeld › Babel configuration |
| `babel split-horizon` only on symmetric and transitive (wired) networks, where `babel wired` enables it by default; wireless interfaces keep the default `no babel split-horizon`, and any wired interface on a link that is not symmetric and transitive carries `no babel split-horizon` after `babel wired` (`no babel split-horizon` is always correct) | babeld › Babel configuration |
| Keep the FRR defaults for every timer, cost, diversity factor, channel, and RTT parameter unless the request gives a value | babeld › Babel configuration |

The rest of the tables below apply when the request asks for the feature or gives what it
needs; absent, they add neither a line nor a warning.

## Security

| Rule | Note | Source |
|------|------|--------|
| `redistribute ipv4 <kind>` and `redistribute ipv6 <kind>` only for the address families and route kinds the request asks to originate into Babel | `babeld.rst` defines no `distribute-list` or `route-map` `clicmd`, and on `frr:10.5.0` *babeld* rejects `route-map` on `redistribute`, so in this pack every `redistribute` line exports all routes of that address family and kind into Babel. On `frr:10.5.0`, `network <interface>` alone does not originate local prefixes | babeld › Babel redistribution |
| Enable `network <interface>` only on interfaces where Babel neighbours are intended | *babeld* implements RFC 6126 and has no authentication commands in `babeld.rst` or `frr:10.5.0`, so any interface enabled with `network` accepts unauthenticated Babel peers | babeld › Babel; babeld › Babel configuration |

## Control Plane Minimization

The `daemons` file enables `babeld` the way `ospfd=yes` enables *ospfd*, with *zebra*, which
must be running before *babeld* is invoked and whose restart requires *babeld* to be restarted
too; any redistributed protocol runs the daemon its own pack names, and any other daemon needs
the explicit justification `TECH.md` › Daemons asks for. Babel runs on no interface the request
did not name. [ospfd › Multi-instance Support; babeld › Configuring babeld; babeld › Babel configuration]

## Security Regression

Adding `network <interface>` for an interface the request did not name, or adding
`redistribute <ipv4|ipv6> <kind>` for an address family or route kind the request did not ask
to originate, is built only after a `SECURITY WARNING` and explicit user confirmation. Without
the confirmation, nothing is built. [babeld › Babel configuration; babeld › Babel redistribution]

## Performance

| Rule | Note | Source |
|------|------|--------|
| `babel diversity` when the request enables radio frequency diversity (highly recommended in networks with many wireless nodes), paired with `babel diversity-factor` (1 to 256) and per-interface `babel channel` as the request gives | Default `diversity-factor` is 256, meaning diversity plays no role in route selection; `babeld.rst` notes you will probably want to set it to 128 or less on nodes with multiple independent radios. `babel channel` takes `1` to `254`, `interfering` (wireless default), or `noninterfering` (wired default): noninterfering interfaces only interfere with themselves, interfering interfaces interfere with all other channels except noninterfering channels, and numbered channels interfere with interfering interfaces and interfaces with the same channel number | babeld › Babel configuration |
| `babel hello-interval` and `babel update-interval` only with the values the request gives (20 to 655340 ms), each with a `!` comment stating its effect | Defaults are 4000 ms (hello) and 20000 ms (update). On wired links Babel notices a link failure within two hello intervals; on wireless links link quality is reestimated at every hello interval. Because Babel makes extensive use of triggered updates, `update-interval` can be set to fairly high values on links with little packet loss | babeld › Babel configuration |
| `babel enable-timestamps` on both ends of a link when the request asks for RTT-based cost, with `babel rtt-min`, `babel rtt-max`, `babel max-rtt-penalty`, and `babel rtt-decay` written only for values the request gives | Default is `no babel enable-timestamps`. Additional cost is linear in `(rtt - rtt-min)` (default `rtt-min` 10 ms) up to `max-rtt-penalty` (default 150) at `rtt-max` (default 120 ms), with exponential moving average decay `rtt-decay`/256 (default 42; higher values discard old samples faster). Setting `babel max-rtt-penalty 0` effectively disables RTT-based cost. On `frr:10.5.0`, RTT stays `0.000` (and `rttcost` `0`) when only one neighbor on the link enables timestamps | babeld › Babel configuration |
| `babel smoothing-half-life` only with the value the request gives (0 to 65534 s), with a `!` comment stating its effect | Default is 4 s. Larger values reduce route oscillation at the cost of very slightly increasing convergence time; `0` disables hysteresis and is suitable for wired networks | babeld › Babel configuration |
| `babel rxcost` only when the request explicitly asks to set the base receive cost (1 to 65534), placed after `babel wired` or `babel wireless`, with a `!` comment stating its effect | `babeld.rst` cautions not to use `babel rxcost` unless you know what you are doing (it suggests acting on cost using route maps, though `frr:10.5.0` has no route-map command in *babeld*). On wireless interfaces it is the ETX reception-cost multiplier (default 256); on wired interfaces it is the cost advertised to neighbours (default 96 on `frr:10.5.0`) | babeld › Babel configuration |
| `babel resend-delay` only when the request explicitly gives a value (20 to 655340 ms), with a `!` comment stating its effect | Default is 2000 ms; `babeld.rst` notes you probably do not want to tweak this value | babeld › Babel configuration |
| Every timer, threshold, diversity factor, or cost override carries a `!` comment stating its expected effect | | babeld › Babel configuration |
