#!/usr/bin/env python3
"""Run only inside the harness's bounded command worker."""
import ctypes
import os
import sys
fd=os.open(sys.argv[1],os.O_RDONLY|os.O_DIRECTORY)
try:
    libc=ctypes.CDLL(None,use_errno=True)
    if libc.syncfs(fd)!=0:raise OSError(ctypes.get_errno(),'syncfs failed')
finally:os.close(fd)
