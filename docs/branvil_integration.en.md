# Running member work on a registered runner

On a Windows or Linux machine with a working Microsandbox runtime, connect
to the Hub using the GuildBotics SSH forwarding setup and run
`guildbotics runner join`. Complete the owner approval displayed by the
command. The enrolled runner connects out through the forward.

In the Hub, open **Settings → CI**, select the runner and enable **Member
runs**. The Hub can run member work by default. Other runners start with
member work disabled and build their snapshot after the switch is enabled.
CI jobs and member runs share the machine limits. Running work can finish
after its switch is turned off.

If a workspace declares a custom image, the runner uses the copy for its CPU
from the local Microsandbox SDK store it shares with CI. The existing image
sync supplies the image to the runner. Both the reference and the digest
declared for that CPU must match for the runner to take the work. **Settings →
CI** shows preparation failures for missing images, mismatched images and
missing CPU declarations.

Work with allowed filesystem folders
(`cli_agent_filesystem_grants.yml`) runs on the Hub.

On Windows, a Windows Firewall prompt for `msb.exe` can appear when a member run
starts. Allowing it is not required: CI jobs and member runs work with inbound
traffic blocked.

The Hub gives CI jobs priority and then places member work in this order.

1. The machine holding that work's checkout.
2. A machine with an idle checkout for the same repository. A runner wins
   if both a runner and the Hub have one.
3. A runner with free capacity.
4. The Hub.

A runner is eligible if it reported within 60 seconds, has member runs enabled,
matches the Hub version, has the run's snapshot ready and has room after CI
reservations. Among runners with the same priority, the one with more free
execution slots wins. If they have the same number, the first to poll wins.
The Hub takes overflow and Hub-only runs as soon as it has room.

A continuation waits for its checkout's machine. After ten minutes without
being able to start there, the Hub can move the work and rebuild the checkout
from the published branch. Each machine keeps one idle checkout per
workspace, member and repository. Runners reuse it after reconnecting or
after the Hub restarts. The Hub tells a runner when it can remove extra
checkouts and checkouts from work that moved elsewhere.

A runner shares sccache across runs for the same workspace and member.
sccache has a 4 GiB cache limit and the mount has an 8 GiB write quota. The
runner removes unused caches after the Hub sees a workspace unregistered
or a member removed.

The Hub records where the run took place. Provider credentials and Git pushes
stay on the Hub. Runner network listeners bind to loopback.
