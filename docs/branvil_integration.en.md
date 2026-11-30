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

Member work stays with its checkout whenever that machine can start it.
After ten minutes without capacity or contact, or with the switch turned off,
the Hub can move the work and rebuild the checkout from the published branch.
The Hub records where the run took place. Provider credentials and Git pushes
stay on the Hub. Runner network listeners bind to loopback.
