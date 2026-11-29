# Wireless Mesh Node With Radio Frequency Diversity

A multi-radio wireless mesh transit node (`wlan0` on channel 1 and `wlan1` on channel 11) in a
network with many wireless nodes. The request enables radio frequency diversity
(`babel diversity`) with `babel diversity-factor 128` and assigns each radio's channel. Both
interfaces keep the wireless defaults (no split-horizon, ETX link quality estimation, 4 s
smoothing half-life). The node forwards Babel routes across the mesh without originating local
prefixes, so no `redistribute` line is written.

A reference for shape. Copy the structure, never the interfaces or channel numbers.

```
interface wlan0
 babel wireless
 babel channel 1
exit
!
interface wlan1
 babel wireless
 babel channel 11
exit
!
router babel
 babel diversity
 ! 128/256 weights radio diversity in route selection on a multi-radio node (default 256 disables it)
 babel diversity-factor 128
 network wlan0
 network wlan1
exit
!
```

What the shape demonstrates:

- `babel wireless` placed before `babel channel` on each radio interface so changing the
  medium never resets the channel assignment
- `babel diversity` paired with `babel diversity-factor 128` (with a `!` comment explaining
  its effect) and per-interface numbered channels (`babel channel 1` and `babel channel 11`)
- wireless defaults preserved (`no babel split-horizon` and default 4 s smoothing half-life
  left implicit)
- transit-only operation without `redistribute`: on `frr:10.5.0`, `network` alone discovers
  neighbours and forwards learned Babel routes across interfaces

Sources: babeld › Babel configuration.
