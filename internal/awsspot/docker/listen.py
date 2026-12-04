#!/usr/bin/python3
"""One-job listener with the shared process-lifetime supervisor."""
from supervise import main

if __name__ == '__main__':
    main(hooks=False)
