# DMVPN Spoke Protected By IPsec

A spoke whose tunnel `gre1` the request protects with IPsec, by the strongSwan connection
`dmvpn` it names. The hub is known by its NBMA address, `198.51.100.10`, and the request asks for
no spoke-to-spoke traffic: the spoke reaches the other spokes only through the hub. The routing
protocol over the tunnel is left out here.

A reference for shape. Copy the structure, never the addresses, profile or interfaces.

```
! WARNING: FRR does not create the GRE tunnel gre1; it is created on the host
interface gre1
 ip address 10.0.0.2/32
 ip nhrp network-id 1
 ip nhrp nhs dynamic nbma 198.51.100.10
 ! WARNING: strongSwan, patched for nhrpd, must hold the connection dmvpn; FRR does not configure it
 tunnel protection vici profile dmvpn
 tunnel source eth0
exit
!
```

What the shape demonstrates:

- `tunnel protection vici profile` naming the strongSwan connection the request gives, with the
  warning that strongSwan lives on the host; on `frr:10.5.0`, without strongSwan the spoke
  registers with no hub
- no `ip nhrp shortcut`: without spoke-to-spoke traffic in the request, the traffic goes through
  the hub

Sources: nhrpd › Integration with IKE; nhrpd › IPSec configuration example; nhrpd › Spoke1 configuration; nhrpd › Configuring NHRP; nhrpd › Routing Design.
