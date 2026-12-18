#!/bin/sh

# send message from stdin to kafka topic

TOPIC=${1:-platform.inventory.events}
tr '\n' ' ' | make -s -C "$(dirname "$0")/../.." kafka-produce TOPIC="$TOPIC"
