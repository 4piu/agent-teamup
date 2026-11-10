# COPYGUARD (AT-101) integration cases

Run `python3 acceptance/copyguard/run.py` at the exact reviewed tester-first head.
The shared build installs the exact checkout into a scratch seed. Five independent
cases run in parallel with no retries and a 120-second limit per case. Logs,
binary hashes, exact head, results and retained state go to `teamup-work/logs/copyguard/`.
Homes and runtime files are disposable; no live room or signed-in app is used.
The only native harness is the existing model-free `fake-claude` fixture.

| Case | Rules | Oracle |
|---|---|---|
| I-1 | C-2/C-4 | Live descriptor copied by `cp -a`; status (including JSON), send, down, forced down, Web UI, destroy, core install and production test-connector discovery all refuse with exact copy text. Copy tree and original descriptor/PID/event sequence unchanged. Stop original; copy starts and sends; original then refuses. |
| I-2 | C-3/C-4 | Copy made while stopped has no descriptor; with original running, up/status refuse and original remains unchanged. |
| I-3 | C-1/C-2/C-6 | Existing history and managed worker survive real core install and private-home launcher self-update. Root/subfolder/symlink status works; worker freshly reconnects after restart; descriptor/health contain protocol2 and canonical root/device/inode. |
| I-4 | C-2/C-7 | `cp -a` copy retains the live descriptor; `bwrap --unshare-net --unshare-pid` starts a distinct server, sends, and stops while original PID/descriptor/event sequence remain unchanged. Both namespace identities are recorded. Per Alice's 0e13ba9 ruling, network isolation alone shares the original PID and must refuse. |
| I-5 | C-5 | Rename manually held running root, exact moved-folder status error, normal down from new root, then restart and send; new identity names new root. |

The first copy-status assertion intentionally stops I-1 on an unfixed build before
destructive commands can act on the other scratch copy. The candidate executes
the entire journey. No assertion is weakened for the baseline.

Cleanup records owned server PIDs and start ticks and signals only those exact
processes; scratch state is retained externally before runtime scratch removal.
