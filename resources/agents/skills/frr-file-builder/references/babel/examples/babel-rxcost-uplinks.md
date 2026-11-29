# Wired Router With Explicit Receive Cost and Kernel Redistribution

A wired router with two uplinks (`eth0` primary and `eth1` backup) that redistributes IPv4 and
IPv6 kernel routes into Babel. `eth0` keeps the wired default receive cost (`96` on
`frr:10.5.0`). On `eth1`, the request explicitly overrides the base receive cost with
`babel rxcost 512` (placed after `babel wired` so `babel wired` does not reset it back to the
default). `babeld.rst` cautions against using `babel rxcost` unless you know what you are
doing; on `frr:10.5.0`, *babeld* offers no route-map command to adjust cost instead.

A reference for shape. Copy the structure, never the interfaces or cost values.

```
interface eth0
 babel wired
exit
!
interface eth1
 babel wired
 ! raises base receive cost advertised to wired neighbours to 512 (default 96 on frr:10.5.0)
 babel rxcost 512
exit
!
router babel
 network eth0
 network eth1
 redistribute ipv4 kernel
 redistribute ipv6 kernel
exit
!
```

What the shape demonstrates:

- `babel wired` placed before `babel rxcost 512` so changing the interface medium does not
  overwrite `rxcost` back to the wired default
- `babel rxcost` written only when explicitly requested, with a `!` comment stating its effect
- `redistribute ipv4 kernel` and `redistribute ipv6 kernel` exporting kernel routes for both
  address families in one `router babel` instance

Sources: babeld › Babel; babeld › Babel configuration; babeld › Babel redistribution.
