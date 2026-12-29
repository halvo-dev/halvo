# Network

Players and services reach your server through ports. The primary port belongs to the address that players enter. You need more ports only for extra services, for example Bedrock players, a voice chat plugin or a web map.

You find this section as **Network** under **More**.

## Add a port

1. Open **Network** and select **Add a port**.
2. The panel picks the next free port. You cannot choose the number yourself.
3. Select **Add notes** and write down what the port is for.
4. Enter the new number in the settings of the plugin. Use the same number there.
5. Restart the server. The new port works only after that.

If you need a certain number, ask an admin.

If the button is locked, the page says why. Usually your server has reached its port limit, or an admin has turned off adding ports on this node.

## Change the primary port

Select **Make primary** at the port that players should use. It applies at the next start or restart. Tell your players the new address.

## Remove a port

Open the menu of the port and select **Remove**. After the next restart nobody can connect to it any more. The primary port cannot be removed; make another one primary first.

## If players cannot join

1. Check that the state of the server is **Running**.
2. Copy the address at the top of the server page and compare it with the one that players use.
3. Look into the [console](console.md) for errors.
4. If you have changed ports, restart the server.
5. If the settings of the game contain a port, it has to be the primary one.
