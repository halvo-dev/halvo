#!/usr/bin/env python3
"""Minecraft status RTT sampler, entered into the proxy's network namespace."""
import json
import os
import socket
import struct
import sys
import time


def varint(value):
    result = bytearray()
    while True:
        byte = value & 127
        value >>= 7
        result.append(byte | (128 if value else 0))
        if not value:
            return bytes(result)


def read_exact(stream, count):
    result = bytearray()
    while len(result) < count:
        data = stream.recv(count - len(result))
        if not data:
            raise RuntimeError("Status connection closed")
        result.extend(data)
    return bytes(result)


def read_varint(stream):
    value = 0
    for shift in range(0, 35, 7):
        byte = read_exact(stream, 1)[0]
        value |= (byte & 127) << shift
        if not byte & 128:
            return value
    raise RuntimeError("Oversized status varint")


def packet(stream, payload):
    stream.sendall(varint(len(payload)) + payload)


def status_ping(host, port, server_address=None):
    # Connect to the resolved address; the handshake names the address Velocity uses.
    with socket.create_connection((host, port), timeout=3) as stream:
        address = (server_address or host).encode("ascii")
        packet(stream, b"\0" + varint(772) + varint(len(address)) + address + struct.pack(">H", port) + b"\1")
        packet(stream, b"\0")
        length = read_varint(stream)
        if length > 65536:
            raise RuntimeError("Oversized status response")
        response = read_exact(stream, length)
        if not response.startswith(b"\0"):
            raise RuntimeError("Invalid status response")
        nonce = struct.pack(">q", time.monotonic_ns())
        start = time.perf_counter_ns()
        packet(stream, b"\1" + nonce)
        if read_varint(stream) != 9 or read_exact(stream, 9) != b"\1" + nonce:
            raise RuntimeError("Invalid status pong")
        return (time.perf_counter_ns() - start) / 1_000_000


def main():
    config = json.load(sys.stdin)
    # PID and endpoint are validated by the parent against its own container.
    with open(f"/proc/{int(config['pid'])}/ns/net", "rb") as namespace:
        os.setns(namespace.fileno(), os.CLONE_NEWNET)
    end = time.monotonic() + config["seconds"]
    while time.monotonic() < end:
        start = time.monotonic()
        print(json.dumps({"ms": status_ping(config["host"], config["port"], config.get("server_address"))}), flush=True)
        time.sleep(max(0, 1 - (time.monotonic() - start)))


if __name__ == "__main__":
    main()
