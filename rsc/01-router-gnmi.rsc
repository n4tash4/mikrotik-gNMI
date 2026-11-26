# Deploy the central gNMI agent as a RouterOS container.
# Example values: container 10.0.20.6 on bridge-containers (gateway 10.0.20.1),
# management network 10.0.10.0/24, devices named <host>.example.com.
# Replace them with your own. Check /interface/veth print and /ip arp print
# before choosing the address.
#
# The agent holds no passwords. Callers use their own RouterOS accounts, so each
# device needs a user whose group has: read, rest-api, api (and write for Set).
#
# TLS: the agent reads the router certificate that mikrotik-certbot-multidevice
# keeps in its archive directory, and follows each renewal (see README, "TLS for
# the agent"). Mount only the lineage directory, read-only.

/interface veth add name=veth-gnmi address=10.0.20.6/24 gateway=10.0.20.1
/interface bridge port add bridge=bridge-containers interface=veth-gnmi

# Clients connect to the router's own name on tcp/9339, which is the name its
# certificate covers. This rule forwards that port to the container.
/ip firewall nat add chain=dstnat action=dst-nat protocol=tcp dst-port=9339 \
    dst-address-type=local in-interface-list=mgmt to-addresses=10.0.20.6 to-ports=9339 \
    comment="gNMI agent: tcp/9339 on the router to the container"

# Only if your forward chain does not already allow container traffic, let
# clients reach the agent and the agent reach the management network.
# /ip firewall filter add chain=forward action=accept protocol=tcp dst-port=9339 src-address=10.0.10.0/24 dst-address=10.0.20.6
# /ip firewall filter add chain=forward action=accept protocol=tcp dst-port=443 src-address=10.0.20.6 dst-address=10.0.10.0/24

/container envs add list=gnmi key=TARGET_DOMAIN value="example.com"
/container envs add list=gnmi key=ALLOW_CIDRS value="10.0.10.0/24"
/container envs add list=gnmi key=TLS_CERT value="/le/fullchain*.pem"
/container envs add list=gnmi key=TLS_KEY value="/le/privkey*.pem"
/container mounts add list=gnmi src=/storage/container-data/certbot/letsencrypt/archive/router.example.com dst=/le mode=ro
# dns= must be a resolver that knows your device names (the router itself here).
/container add file=storage/gnmi-arm64.tar interface=veth-gnmi envlists=gnmi mountlists=gnmi \
    root-dir=/storage/containers/gnmi dns=10.0.20.1 hostname=gnmi logging=yes \
    start-on-boot=yes restart-policy=on-failure comment="gNMI agent"
