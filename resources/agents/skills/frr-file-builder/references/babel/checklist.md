# Babel Checklist

Answer every item against the artifact as it stands: met, not applicable with a reason, or
violated.

## Security

| # | Check | Source |
|---|-------|--------|
| 1 | `network <interface>` under `router babel` appears only for the interfaces the plan names | babeld › Babel configuration |
| 2 | `redistribute ipv4 <kind>` and `redistribute ipv6 <kind>` appear only for the address families and route kinds the plan asks to originate into Babel, and carry no `route-map` | babeld › Babel redistribution |
| 3 | `daemons` enables `zebra`, `babeld`, and any daemon needed by redistributed protocols, and any other daemon only with a justification in the plan | ospfd › Multi-instance Support; babeld › Configuring babeld |

## Performance

| # | Check | Source |
|---|-------|--------|
| 4 | When `babel diversity` is enabled, `babel diversity-factor` and per-interface `babel channel` lines carry only the values the request gives, with a `!` comment stating the diversity factor's effect | babeld › Babel configuration |
| 5 | `babel hello-interval`, `babel update-interval`, `babel smoothing-half-life`, and `babel resend-delay` appear only with values the request gives, each with a `!` comment stating its expected effect | babeld › Babel configuration |
| 6 | `babel enable-timestamps` and RTT parameters (`babel rtt-decay`, `babel rtt-min`, `babel rtt-max`, `babel max-rtt-penalty`) appear only where the plan asks for RTT-based cost (or disables RTT-based cost with `babel max-rtt-penalty 0`), with `!` comments on any tuned thresholds | babeld › Babel configuration |
| 7 | `babel rxcost` appears only where the request explicitly asks to set the base receive cost, with a `!` comment stating its effect | babeld › Babel configuration |

## Integrity

| # | Check | Source |
|---|-------|--------|
| 8 | Every interface named in `network <interface>` that the plan declares wired carries `babel wired`, and every wired interface on a link that is not symmetric and transitive carries `no babel split-horizon` | babeld › Babel configuration |
| 9 | Inside every `interface` block, `babel wired` or `babel wireless` precedes `babel split-horizon`, `babel channel`, and `babel rxcost` | babeld › Babel configuration |
| 10 | A single `router babel` block handles both IPv4 and IPv6 | babeld › Babel; babeld › Babel configuration |
| 11 | Every `interface` block with `babel ...` lines has a matching `network <interface>` under `router babel` | babeld › Babel configuration |
