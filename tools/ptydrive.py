#!/usr/bin/env python3
"""Drive a TUI in a pty: ptydrive.py OUTFILE 'cmd' delay:keys delay:keys ...
keys use \\r for enter, \\x1b for esc."""
import os, pty, sys, time, select, struct, fcntl, termios, signal
out, cmd, steps = sys.argv[1], sys.argv[2], sys.argv[3:]
pid, fd = pty.fork()
if pid == 0:
    os.environ['TERM'] = 'xterm-256color'
    os.execvp('sh', ['sh', '-c', cmd])
fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack('HHHH', 40, 150, 0, 0))
buf = b''
def pump(t):
    global buf
    end = time.time() + t
    while time.time() < end:
        r, _, _ = select.select([fd], [], [], 0.05)
        if r:
            try:
                d = os.read(fd, 65536)
            except OSError:
                return False
            if not d:
                return False
            # Answer terminal queries like a real xterm would.
            if b'\x1b]11;?' in d:
                os.write(fd, b'\x1b]11;rgb:0000/0000/0000\x1b\\')
            if b'\x1b[6n' in d:
                os.write(fd, b'\x1b[1;1R')
            buf += d
    return True
alive = True
for s in steps:
    delay, keys = s.split(':', 1)
    alive = pump(float(delay))
    if not alive:
        break
    os.write(fd, keys.encode().decode('unicode_escape').encode())
if alive:
    pump(2)
try:
    wpid, status = os.waitpid(pid, os.WNOHANG)
    print('exited' if wpid else 'still running', status)
    if not wpid:
        os.kill(pid, signal.SIGTERM)
except ChildProcessError:
    print('exited')
open(out, 'wb').write(buf)
