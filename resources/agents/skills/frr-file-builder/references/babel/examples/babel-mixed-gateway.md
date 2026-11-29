# Mixed Wired and Wireless Edge Gateway

A gateway bridging a low-loss wired backbone (`eth0`) to a wireless mesh (`wlan0`) and
originating IPv4 static routes and IPv6 connected prefixes into Babel. On the wired backbone,
the request raises `babel hello-interval` to 12000 ms and `babel update-interval` to 36000 ms
to reduce periodic control traffic where triggered updates handle topology changes. The
wireless interface keeps the wireless defaults.

A reference for shape. Copy the structure, never the interfaces or timer values.

```
interface eth0
 babel wired
 ! 12000 ms wired hello detects link failure within two hello intervals, 24000 ms (default 4000 ms)
 babel hello-interval 12000
 ! 36000 ms periodic update relies on triggered updates on a low-loss wired link (default 20000 ms)
 babel update-interval 36000
exit
!
interface wlan0
 babel wireless
exit
!
router babel
 network eth0
 network wlan0
 redistribute ipv4 static
 redistribute ipv6 connected
exit
!
```

What the shape demonstrates:

- wired and wireless interfaces combined in a single `router babel` instance, each with its
  own medium mode (`babel wired` on `eth0`, `babel wireless` on `wlan0`)
- `babel hello-interval` and `babel update-interval` written only with the values the request
  gives, each with a `!` comment stating its expected effect
- per-address-family redistribution (`redistribute ipv4 static` and `redistribute ipv6 connected`)
  without any unsupported `route-map` argument

Sources: babeld › Babel; babeld › Babel configuration; babeld › Babel redistribution; babeld › Babel sample configuration file.
