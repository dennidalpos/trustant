create the an file nginx.yaml with a service trustant-svc exposing only the port 8910 (4096 and 5173 stay container ports of the pod, reached through the Trustant server so the host session gate applies)

and an ingress nginx forwarding http and https on the root path to:
for the domains trustant.miniops.me on port 8910 trustant-ing
for the domain truacp.miniops.me on the port 8910 truacp-ing (the Trustant server proxies it to TruACP on 4096 and checks the host session when local authentication is on)
for the domain vite.miniops.me on the port 8910 vite-ing (the Trustant server proxies it to Vite on 5173 and checks the host session when local authentication is on)

write the same also for traefik.yaml with the same ingresses and service but for traefik

