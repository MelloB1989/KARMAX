# Ends all that runs as the chat's user, and removes what it left. Another chat's
# files and processes are another user's, so nothing here can touch them.
[ "$(id -u)" -ge 10101 ] || exit 1
kill -KILL -1 2>/dev/null
cd /work || exit 1
find /tmp /var/tmp /dev/shm -xdev -mindepth 1 -user "$(id -u)" -delete 2>/dev/null
find "./$1" -delete 2>/dev/null
[ ! -e "./$1" ] || [ "$(stat -c %u "./$1")" != "$(id -u)" ]
