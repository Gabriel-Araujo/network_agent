# DMVPN Spoke With Shortcut Tunnels

A spoke of the DMVPN whose hub is at NBMA address `198.51.100.10` and tunnel address
`10.0.0.254`. The spoke registers with `ip nhrp nhs dynamic`, as the sample spokes write it even
when their BGP session names the hub's tunnel address; on `frr:10.5.0`, the spoke learns the
tunnel address of the hub when it registers, and its iBGP session to `10.0.0.254` comes up. The
spoke talks to the other spokes directly through shortcut tunnels, as the request asks. Its
tunnel `gre1` reaches the NBMA network over `eth0`. iBGP to the hub, the route reflector,
announces the LAN behind the spoke. The request gives no IPsec.

A reference for shape. Copy the structure, never the AS, addresses or interfaces.

```
! WARNING: FRR does not create the GRE tunnel gre1; it is created on the host
interface gre1
 ip address 10.0.0.1/32
 ip nhrp network-id 1
 ip nhrp nhs dynamic nbma 198.51.100.10
 ip nhrp shortcut
 ! WARNING: no IPsec protection on gre1
 tunnel source eth0
exit
!
router bgp 65000
 bgp router-id 10.0.0.1
 neighbor 10.0.0.254 remote-as 65000
 neighbor 10.0.0.254 description hub, the route reflector over the DMVPN tunnel
 ! WARNING: no authentication on the session with 10.0.0.254
 !
 address-family ipv4 unicast
  neighbor 10.0.0.254 activate
  ! WARNING: 172.16.1.0/24 must be in the RIB, or BGP will not advertise it
  network 172.16.1.0/24
 exit-address-family
exit
!
```

What the shape demonstrates:

- `ip nhrp nhs dynamic`, as the sample spokes write it even when their BGP session names the hub's
  tunnel address
- `ip nhrp shortcut`, only because the request asks for spoke-to-spoke traffic
- the BGP session to the tunnel address of the hub, which the spoke reaches by the host route
  *nhrpd* creates when a connection with the hub is established; on `frr:10.5.0`, the session
  comes up with the hub of `nhrp-hub.md`
- the tunnel address as a host prefix, `tunnel source`, and the warnings for the GRE tunnel of
  the host and for the missing IPsec

Sources: nhrpd › Configuring NHRP; nhrpd › Routing Design; nhrpd › NHRP; nhrpd › Spoke1 configuration; nhrpd › IPSec configuration example; bgp › ASN and Router ID; bgp › Defining Peers; bgp › Configuring Peers; bgp › IPv6 Support; bgp › Networks.
