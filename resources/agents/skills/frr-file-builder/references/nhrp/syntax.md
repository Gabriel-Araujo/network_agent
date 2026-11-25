# NHRP Syntax

How the NHRP part of a configuration is written. The file header, the block order, the
interface headers and the Secrets are rules of the skill body; the lines of the routing
protocol follow its pack; the warnings come from `doctrine.md`.

## Shape

One spoke registering with one hub via `ip nhrp nhs dynamic`, without shortcut tunnels and with
no IPsec given by the request. Replace every `<...>` with a value from the request, and keep the
order, the indentation and the `!` separator lines:

```
! WARNING: FRR does not create the GRE tunnel <tunnel>; it is created on the host
interface <tunnel>
 ip address <tunnel address/32>
 ip nhrp network-id 1
 ip nhrp nhs dynamic nbma <hub NBMA address>
 ! WARNING: no IPsec protection on <tunnel>
 tunnel source <NBMA interface>
exit
!
```

## Rules

The shape generalizes by these rules. Each cites the `.rst` section it rests on.

- Every NHRP line of a tunnel goes in its `interface` block. `nhrp nflog-group` is global and
  goes before the interfaces. On `frr:10.5.0`, `show running-config` writes the interface lines
  in this order, which the shape follows: `ip address`, `ip nhrp authentication`,
  `ip nhrp holdtime`, `ip nhrp network-id`, `ip nhrp nhs`, `ip nhrp redirect`,
  `ip nhrp registration no-unique`, `ip nhrp shortcut`, `tunnel protection`, `tunnel source`.
  A warning that takes the place of a line stands where the line would.
  [nhrpd › Configuring NHRP; nhrpd › Hub Functionality; nhrpd › HUB configuration example]
- `ip nhrp network-id` enables NHRP on the interface. Interfaces with the same ID are one NBMA
  network. [nhrpd › Configuring NHRP]
- The tunnel address is a host prefix, `/32`: the corpus assigns it so, and *nhrpd*
  automatically creates host routes to the tunnel for the hosts it connects to. The subnet of the
  tunnel addresses goes in the routing protocol of the hubs. [nhrpd › Routing Design]
- `tunnel source <interface>` on every NHRP interface, as the hub and the three spokes of the
  sample configurations write `tunnel source eth0`; on `frr:10.5.0`, it binds the tunnel to the
  interface that reaches the NBMA network, and a spoke without it registers with no hub.
  [nhrpd › HUB configuration example; nhrpd › Spoke1 configuration; nhrpd › Spoke2 configuration; nhrpd › Spoke3 configuration]
- A spoke gets one `ip nhrp nhs` line per hub: `ip nhrp nhs dynamic nbma <NBMA address>`, as the
  sample spokes write it even when their BGP session names the hub's tunnel address, or
  `ip nhrp nhs <hub tunnel address> nbma <NBMA address>` when the request asks for the hub's
  tunnel address in NHRP or gives an FQDN (only this form takes an FQDN). A hub gets none. The
  `clicmd` ends both forms with `[priority (0-255)]`; `frr:10.5.0` rejects it, so it is never
  written. [nhrpd › Configuring NHRP; nhrpd › NHRP; nhrpd › HUB configuration example; nhrpd › Spoke1 configuration]
- `ip nhrp redirect` goes on a hub, `ip nhrp shortcut` and `ip nhrp registration no-unique` on
  a spoke, as their descriptions place them. The sample configurations write all three on the
  hub and on every spoke. [nhrpd › Configuring NHRP; nhrpd › Hub Functionality; nhrpd › HUB configuration example; nhrpd › Spoke1 configuration; nhrpd › Spoke2 configuration; nhrpd › Spoke3 configuration]
- `ip nhrp holdtime` takes a value in seconds, from 1 to 65000. [nhrpd › Configuring NHRP]
- `tunnel protection vici profile <profile>` names the strongSwan connection that protects the
  tunnel, as `profile dmvpn` names `conn dmvpn` of `ipsec.conf` in the samples.
  [nhrpd › Integration with IKE; nhrpd › IPSec configuration example; nhrpd › Spoke1 configuration]
- `ip nhrp authentication` is never written: its argument is the password itself. In its place
  goes `! WARNING: ip nhrp authentication is left out; add it on the router, never in this file`.
  [nhrpd › Configuring NHRP]
- On a hub, the routing protocol over the tunnels carries the subnet of the tunnel addresses and
  redistributes the NHRP routes; in BGP, `network <tunnel subnet>` and `redistribute nhrp` go in
  `address-family ipv4 unicast`. The `bgp` pack writes `network` with its RIB warning: on
  `frr:10.5.0`, a subnet of `/32` tunnel addresses is not in the RIB and is not advertised. This
  pack writes `redistribute nhrp`. [nhrpd › Routing Design; nhrpd › HUB configuration example]
