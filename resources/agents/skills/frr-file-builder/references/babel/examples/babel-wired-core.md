# Wired Dual-Stack Babel Router

A router on a wired network with two Babel links (`eth0` and `eth1`) that originates its own
IPv4 and IPv6 connected prefixes into one double-stack Babel instance. Both links are wired
and symmetric/transitive, so `babel wired` enables wired optimisations including split-horizon
by default, and the request disables hysteresis (`babel smoothing-half-life 0`) for the wired
network. No link timers or costs are overridden.

A reference for shape. Copy the structure, never the interfaces.

```
interface eth0
 babel wired
exit
!
interface eth1
 babel wired
exit
!
router babel
 ! 0 disables hysteresis, suitable for wired networks (default 4 s)
 babel smoothing-half-life 0
 network eth0
 network eth1
 redistribute ipv4 connected
 redistribute ipv6 connected
exit
!
```

What the shape demonstrates:

- one `router babel` instance carrying both IPv4 and IPv6
- `babel wired` on each wired interface, enabling split-horizon by default without writing the
  redundant `babel split-horizon` line
- `babel smoothing-half-life 0` with a `!` comment stating its effect, written only because
  the request asks to disable hysteresis on a wired network
- `redistribute ipv4 connected` and `redistribute ipv6 connected` originating local prefixes,
  because on `frr:10.5.0` `network <interface>` alone forms neighbours and forwards Babel
  routes without originating local prefixes

Sources: babeld › Babel; babeld › Babel configuration; babeld › Babel redistribution.
