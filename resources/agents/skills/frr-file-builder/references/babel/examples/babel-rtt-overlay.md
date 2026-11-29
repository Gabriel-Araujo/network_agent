# RTT-Aware Router Over Variable-Latency Wired Links

A router running Babel over two wired links (`eth0` and `eth1`) whose latencies vary. `eth0`
traverses a non-transitive network, so the request disables split-horizon (`no babel
split-horizon` placed after `babel wired`) and enables RTT-based route selection with tuned
thresholds (`babel enable-timestamps`, `babel rtt-decay 64`, `babel rtt-min 15`,
`babel rtt-max 150`, `babel max-rtt-penalty 200`). On `eth1`, the request keeps timestamps
enabled for the neighbour while disabling RTT-based cost locally (`babel max-rtt-penalty 0`).
On `frr:10.5.0`, RTT stays `0.000` (and `rttcost` `0`) unless both neighbours on a link enable
`babel enable-timestamps`.

A reference for shape. Copy the structure, never the interfaces or RTT thresholds.

```
interface eth0
 babel wired
 no babel split-horizon
 babel enable-timestamps
 ! 64/256 EMA decay discards older RTT samples faster than the default 42
 babel rtt-decay 64
 ! linear RTT penalty starts above 15 ms (default 10 ms)
 babel rtt-min 15
 ! RTT penalty caps at 150 ms (default 120 ms)
 babel rtt-max 150
 ! adds up to 200 to neighbour cost at rtt-max (default 150)
 babel max-rtt-penalty 200
exit
!
interface eth1
 babel wired
 babel enable-timestamps
 ! 0 disables RTT-based cost penalty on eth1 while still sending timestamps
 babel max-rtt-penalty 0
exit
!
router babel
 network eth0
 network eth1
exit
!
```

What the shape demonstrates:

- `babel wired` placed before `no babel split-horizon` on a non-transitive wired link so
  `babel wired` does not reset split-horizon back on
- `babel enable-timestamps` paired with `babel rtt-decay`, `babel rtt-min`, `babel rtt-max`,
  and `babel max-rtt-penalty`, each tuned value carrying a `!` comment stating its effect
- `babel max-rtt-penalty 0` disabling RTT-based cost on a link where timestamps remain on

Sources: babeld › Babel configuration.
