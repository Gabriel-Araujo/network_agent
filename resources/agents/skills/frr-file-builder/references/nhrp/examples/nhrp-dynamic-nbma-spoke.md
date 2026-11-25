# DMVPN Spoke With A Dynamic NBMA Address

A spoke whose NBMA address on `eth0` changes over time, as the request says, registering with
the hub it knows by NBMA address, `198.51.100.10`. The request also asks for NHRP authentication.
The password is a secret, so its line is left out and a warning names the line the operator adds
on the router. The routing protocol over the tunnel is left out here.

A reference for shape. Copy the structure, never the addresses or interfaces.

```
! WARNING: FRR does not create the GRE tunnel gre1; it is created on the host
interface gre1
 ip address 10.0.0.4/32
 ! WARNING: ip nhrp authentication is left out; add it on the router, never in this file
 ip nhrp network-id 1
 ip nhrp nhs dynamic nbma 198.51.100.10
 ! this spoke has a dynamic address that could change over time: the client is allowed not to set the unique flag in its NHRP packets
 ip nhrp registration no-unique
 ! WARNING: no IPsec protection on gre1
 tunnel source eth0
exit
!
```

What the shape demonstrates:

- `ip nhrp registration no-unique` on a spoke with a dynamic address that could change over time
  (the corpus does not say which address; this pack reads it as the NBMA address)
- the left-out warning in the place of `ip nhrp authentication`, never the password itself

Sources: nhrpd › Configuring NHRP; nhrpd › Routing Design; nhrpd › Spoke1 configuration; nhrpd › IPSec configuration example.
