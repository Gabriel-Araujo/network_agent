# DMVPN Hub With Shortcut Tunnels

The hub of a DMVPN whose spokes, `10.0.0.1` and `10.0.0.2`, talk to each other directly through
shortcut tunnels. The tunnel `gre1` reaches the NBMA network over `eth0`, and the request gives
its tunnel address and the tunnel subnet `10.0.0.0/24`. The iptables rule of the host sends the
spoke-to-spoke traffic to NFLOG group 1, the group the request names. iBGP carries the routes
over the tunnels, as `nhrpd › Routing Design` names it for the hubs; the sample configurations
run eBGP to the spokes with `no bgp ebgp-requires-policy`, which the `bgp` pack never writes.
iBGP does not advertise iBGP-learned routes to other iBGP peers, so the hub reflects the routes
of the spokes. The hub carries `network` for the tunnel subnet, which on `frr:10.5.0` is not
advertised while the subnet is not in the RIB, and redistributes the NHRP routes. The request
gives no IPsec.

A reference for shape. Copy the structure, never the AS, addresses, group or interfaces.

```
! WARNING: Traffic Indications need an iptables NFLOG rule of group 1 on the host; FRR does not write it
nhrp nflog-group 1
!
! WARNING: FRR does not create the GRE tunnel gre1; it is created on the host
interface gre1
 ip address 10.0.0.254/32
 ip nhrp network-id 1
 ip nhrp redirect
 ! WARNING: no IPsec protection on gre1
 tunnel source eth0
exit
!
router bgp 65000
 bgp router-id 10.0.0.254
 neighbor 10.0.0.1 remote-as 65000
 neighbor 10.0.0.1 description spoke1, over the DMVPN tunnel
 ! WARNING: no authentication on the session with 10.0.0.1
 neighbor 10.0.0.2 remote-as 65000
 neighbor 10.0.0.2 description spoke2, over the DMVPN tunnel
 ! WARNING: no authentication on the session with 10.0.0.2
 !
 address-family ipv4 unicast
  neighbor 10.0.0.1 activate
  neighbor 10.0.0.1 route-reflector-client
  neighbor 10.0.0.2 activate
  neighbor 10.0.0.2 route-reflector-client
  ! WARNING: 10.0.0.0/24 must be in the RIB, or BGP will not advertise it
  network 10.0.0.0/24
  redistribute nhrp
 exit-address-family
exit
!
```

What the shape demonstrates:

- the hub carries no `ip nhrp nhs`: it is the NHS the spokes register with
- `ip nhrp redirect` and the global `nhrp nflog-group`, only because the request asks for
  spoke-to-spoke traffic, with the warning that the NFLOG rule lives on the host
- the tunnel address as a host prefix, and `tunnel source eth0`, as every node of the sample
  configurations writes it
- the routing protocol of the hub with `network` for the tunnel subnet, which the corpus asks of
  hubs and which on `frr:10.5.0` is not advertised while the subnet is not in the RIB, and with
  `redistribute nhrp`, which on `frr:10.5.0` gives each spoke the tunnel addresses of the others
- the warnings for the GRE tunnel of the host and for the missing IPsec

Sources: nhrpd › Hub Functionality; nhrpd › Configuring NHRP; nhrpd › Routing Design; nhrpd › NHRP; nhrpd › HUB configuration example; nhrpd › IPSec configuration example; bgp › ASN and Router ID; bgp › Defining Peers; bgp › Configuring Peers; bgp › IPv6 Support; bgp › Networks; bgp › Route Reflector.
