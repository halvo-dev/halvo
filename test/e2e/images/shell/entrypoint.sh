#!/bin/ash
# {{NAME}} of the startup line becomes ${NAME}, then the shell runs the line.
line=$(printf '%s' "$STARTUP" | sed -e 's/{{/${/g' -e 's/}}/}/g')
eval "$line"
