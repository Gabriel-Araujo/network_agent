# DMVPN Spoke Of Two Hubs

A spoke that registers with two hubs, each given by its tunnel address and its NBMA address:
`10.0.0.254` at `198.51.100.10` and `10.0.0.253` at `198.51.100.20`. The request gives the NHRP
holdtime, 600 seconds, and asks for no spoke-to-spoke traffic. The routing protocol over the
tunnel is left out here.

A reference for shape. Copy the structure, never the addresses, holdtime or interfaces.

```
! WARNING: FRR does not create the GRE tunnel gre1; it is created on the host
interface gre1
 ip address 10.0.0.3/32
 ! the NBMA address of this spoke stops being advertised as valid after 600 s; by default, registrations go every third of it
 ip nhrp holdtime 600
 ip nhrp network-id 1
 ip nhrp nhs 10.0.0.253 nbma 198.51.100.20
 ip nhrp nhs 10.0.0.254 nbma 198.51.100.10
 ! WARNING: no IPsec protection on gre1
 tunnel source eth0
exit
!
```

What the shape demonstrates:

- one `ip nhrp nhs` per hub, in the form with the tunnel address because the request gives it;
  on `frr:10.5.0`, the spoke registers with both hubs
- no `priority`, which `frr:10.5.0` rejects
- the holdtime only with the value the request gives, with a comment stating its effect

Sources: nhrpd › Configuring NHRP; nhrpd › NHRP; nhrpd › Routing Design; nhrpd › Spoke1 configuration; nhrpd › IPSec configuration example.
