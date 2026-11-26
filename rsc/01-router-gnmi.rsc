# Deploy the central gNMI agent as a RouterOS container.
# Example values: container 10.0.20.6 on bridge-containers (gateway 10.0.20.1),
# management network 10.0.10.0/24, devices named <host>.example.com.
# Replace them with your own. Check /interface/veth print and /ip arp print
# before choosing the address.
#
# The agent holds no passwords. Callers use their own RouterOS accounts, so each
# device needs a user whose group has: read, rest-api, api (and write for Set).
#
# TLS: put tls.crt and tls.key in /storage/container-data/gnmi/certs first
# (see README, "TLS for the agent").

/interface veth add name=veth-gnmi address=10.0.20.6/24 gateway=10.0.20.1
/interface bridge port add bridge=bridge-containers interface=veth-gnmi

# Let clients on the management network reach the agent, and the agent reach
# the management network. Adjust to your firewall layout.
# /ip firewall filter add chain=forward action=accept protocol=tcp dst-port=9339 src-address=10.0.10.0/24 dst-address=10.0.20.6
# /ip firewall filter add chain=forward action=accept protocol=tcp dst-port=443 src-address=10.0.20.6 dst-address=10.0.10.0/24

/container envs add list=gnmi key=TARGET_DOMAIN value="example.com"
/container envs add list=gnmi key=ALLOW_CIDRS value="10.0.10.0/24"
/container mounts add list=gnmi src=/storage/container-data/gnmi/certs dst=/certs
/container add file=storage/gnmi-arm64.tar interface=veth-gnmi envlists=gnmi mountlists=gnmi \
    root-dir=/storage/containers/gnmi hostname=gnmi logging=yes start-on-boot=yes comment="gNMI agent"
