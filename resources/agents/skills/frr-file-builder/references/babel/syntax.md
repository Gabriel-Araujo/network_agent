# Babel Syntax

How the Babel part of a configuration is written. The file header, the block order and the
interface headers are rules of the skill body; any redistributed protocol follows its own pack;
the rules below follow `doctrine.md`.

## Shape

One wired Babel transit interface with no timers changed and no redistribution. Replace every
`<...>` with a value from the request, and keep the order, the indentation and the `!`
separator lines:

```
interface <interface>
 babel wired
exit
!
router babel
 network <interface>
exit
!
```

## Rules

The shape generalizes by these rules. Each cites the `.rst` section it rests on.

- Interface-level `babel ...` lines go in `interface <interface>` (before `router babel`, per
  the skill body order); global `babel ...`, `network` and `redistribute` lines go in
  `router babel`. Inside `interface <interface>`, write `babel wired` or `babel wireless`
  **first**, before `babel split-horizon`, `babel channel` or `babel rxcost`: changing the
  wired/wireless status resets all three, and on `frr:10.5.0` a `babel wired` line loaded after
  them overwrites them back to the wired defaults (`split-horizon` on, `channel noninterfering`,
  `rxcost 96`). [babeld › Babel configuration; babeld › Babel sample configuration file]
- `network <interface>` under `router babel` enables Babel on `<interface>`. On `frr:10.5.0`,
  `network <interface>` enables neighbor discovery and transit forwarding on `<interface>`
  without originating local prefixes; originating local or external prefixes into Babel
  requires `redistribute`. [babeld › Babel configuration; babeld › Babel redistribution]
- `babel wired` enables wired optimisations on a wired interface; `babel wireless` is the
  default and disables optimisations that are only correct on wired interfaces.
  [babeld › Babel configuration]
- `babel split-horizon` is the default on wired interfaces and `no babel split-horizon` is the
  default on wireless interfaces. Write `no babel split-horizon` (after `babel wired`) when a
  wired interface is not on a symmetric and transitive network; omit redundant defaults.
  [babeld › Babel configuration]
- `babel hello-interval (20-655340)` and `babel update-interval (20-655340)` go in `interface`
  and take milliseconds (defaults 4000 ms and 20000 ms). [babeld › Babel configuration]
- Radio frequency diversity uses `babel diversity` and `babel diversity-factor (1-256)`
  (default 256) in `router babel`, paired with `babel channel (1-254)`,
  `babel channel interfering` or `babel channel noninterfering` in `interface` (after
  `babel wired` or `babel wireless`; default `interfering` on wireless, `noninterfering` on
  wired). [babeld › Babel configuration]
- `babel rxcost (1-65534)` goes in `interface`, after `babel wired` or `babel wireless`:
  multiplier for ETX reception cost on wireless interfaces (default 256), or advertised cost on
  wired interfaces (default 96 on `frr:10.5.0`). [babeld › Babel configuration]
- RTT-based cost commands go in `interface`: `babel enable-timestamps` (default
  `no babel enable-timestamps`), `babel rtt-decay (1-256)` (default 42, in units of 1/256),
  `babel rtt-min (1-65535)` in ms (default 10), `babel rtt-max (1-65535)` in ms (default 120),
  and `babel max-rtt-penalty (0-65535)` (default 150; `0` disables RTT-based cost).
  [babeld › Babel configuration]
- Global timers go in `router babel`: `babel smoothing-half-life (0-65534)` in seconds (default
  4 s; `0` disables hysteresis) and `babel resend-delay (20-655340)` in milliseconds (default
  2000 ms). [babeld › Babel configuration]
- `redistribute <ipv4|ipv6> <kind>` goes in `router babel`, one line per address family and
  route kind. On `frr:10.5.0`, valid kinds are `kernel`, `connected`, `local`, `static`, `rip`,
  `ospf`, `isis`, `bgp`, `eigrp`, `nhrp`, `vnc` and `openfabric` for `ipv4`, and `kernel`,
  `connected`, `local`, `static`, `ripng`, `ospf6`, `isis`, `bgp`, `nhrp`, `vnc` and
  `openfabric` for `ipv6`; `route-map` is rejected. [babeld › Babel redistribution]
