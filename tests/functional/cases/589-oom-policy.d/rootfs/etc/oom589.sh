# The main process of a service, with a child that only sleeps. When it is
# asked to, a second child touches 64 MB, more than its cgroup may have: the
# kernel kills that one, the largest. What follows is up to the policy.
f=/run/589-$1
trap 'echo term > $f.term; kill $sleeper; exit 0' TERM
sleep 5890 &
sleeper=$!
echo "$$ $sleeper" > $f.up
while :; do
    if [ -e $f.go ]; then
        rm $f.go
        dd if=/dev/zero of=/dev/null bs=64M count=1 2> /dev/null
        echo $? > $f.dd
    fi
    sleep 0.1
done
