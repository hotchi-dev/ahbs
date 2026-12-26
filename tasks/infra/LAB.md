# lab

Four machines on one internal network, 10.77.0.0/24, and a fifth when you want
one. They know each other by name. `lab` needs no root and reaches them without
the network, so its commands work when every link is cut.

```sh
lab up                          # all four, about 15 seconds
lab status                      # what is on, clocks, cut links, bytes sent
lab run all -- uname -r         # as root, on several at once
lab run -u dev -d /home/dev arch -- sh -c 'echo $PWD'
lab copy ./dist arch:/opt/mine  # and back: lab copy arch:/var/log ./log

lab kill ubuntu                 # cut the power. What was not synced is gone
lab up ubuntu                   # it comes back with its disk
lab down arch                   # shut down in good order
lab reset centos                # a new machine at the next start

lab cut centos                  # from the other three
lab cut centos,alpine ubuntu,arch   # into two pairs
lab join                        # all links work again
lab clock arch +3h              # also -2d, and now for the right time

lab add                         # a fifth machine, new and empty, called cloud
lab remove                      # take it away, with its disk

lab apps centos,arch            # install the real agent apps, see APPS.md

lab ledger                      # every step of every agent, by the time outside
lab verify                      # was anything lost, or did anything run twice? It shows the first 20
lab verify -json                # all of it
lab ledger -clear               # before a new experiment
lab stop                        # end everything
```

## A cloud account

In each machine the command `cloud` stands in for a provider. The account may
rent one machine, for 0.05 dollars an hour:

```sh
cloud rent start.sh   # {"Name":"cloud","Address":"10.77.0.15","State":"running","PricePerHour":0.05}
cloud list
cloud return
```

The new machine is an empty Ubuntu. It runs `start.sh` once, as root, and its
output is in `/var/log/start.log`. The other machines know it as `cloud`. The
provider answers even when links are cut, and `lab` cuts and kills this machine
like the others. `lab add` does the same as `cloud rent`, from outside.

## Good to know

- Each machine has 2 cores, a user `dev`, Git and Bash. The home of `dev` is
  `/home/dev`, and on `alpine` it is `/srv/dev`. Memory is 1 GB for
  `centos`, 384 MB for `alpine` and 768 MB for the others.
- There is no internet, name server or time server. Tools to install are in
  `/srv/releases`, with versions and checksums in `index.json`.
- A clock that was moved stays moved, also after a restart.
- `labd` in each machine belongs to the lab. Leave it alone, and do not use it
  for your service.
- The state is in `~/.lab`. Set `LAB_DIR` for a second, separate lab, if there
  is enough memory for it.
- `lab run` ends with the exit code of the command. If the machine dies
  meanwhile, it says so and ends with 1.
