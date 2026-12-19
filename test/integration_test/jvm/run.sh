#!/usr/bin/env bash

# Copyright 2021 Chaos Mesh Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# See the License for the specific language governing permissions and
# limitations under the License.

set -eu

check_contains() {
    if ! grep -Fq "$1" "$2"; then
        echo "TEST FAILED: $2 DOES NOT CONTAIN '$1'"
        cat "$2"
        exit 1
    fi
}

cur=$( cd "$( dirname "${BASH_SOURCE[0]}" )" && pwd )
source "$cur/../../../hack/dependency-versions.sh"
cd $cur

bin_path=../../../bin

echo "download byteman example"
if [[ ! (-e byteman-example) ]]; then
    git clone --no-checkout https://github.com/chaos-mesh/byteman-example.git
    git -C byteman-example checkout --detach "$BYTEMAN_EXAMPLE_COMMIT"
fi
if [[ $(git -C byteman-example rev-parse HEAD) != "$BYTEMAN_EXAMPLE_COMMIT" ]]; then
    echo "byteman-example must be checked out at $BYTEMAN_EXAMPLE_COMMIT" >&2
    exit 1
fi

export BYTEMAN_HOME="$(cd "$bin_path/tools/byteman" && pwd)"
export PATH="$BYTEMAN_HOME/bin:$PATH"

echo "build && run Java example program helloworld"
cd byteman-example/example.helloworld
javac HelloWorld/Main.java
jar cfme HelloWorld.jar Manifest.txt HelloWorld.Main HelloWorld/Main.class
cd -
java -jar byteman-example/example.helloworld/HelloWorld.jar > helloworld.log &
# make sure it works
sleep 3
cat helloworld.log
# TODO: get the PID more accurately
pid=`pgrep -n java`

echo "run chaosd to inject failure into JVM, and check"

$bin_path/chaosd attack jvm return --class Main --method getnum --port 9288  --value 99999 --pid $pid
sleep 1
check_contains "99999" helloworld.log

$bin_path/chaosd attack jvm exception  --class Main --method sayhello --port 9288 --exception 'java.io.IOException("BOOM")' --pid $pid
sleep 1
check_contains "BOOM" helloworld.log

kill $pid

# TODO: add test for latency, stress and gc

echo "download && run tidb"
case $( uname -m ) in
aarch64) ARCH=arm64;;
arm64) ARCH=arm64;;
*)     ARCH=amd64;;
esac
tidb_dir="tidb-$TIDB_VERSION-linux-$ARCH"
download_cache=${CHAOSD_TOOLS_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/chaosd}
mkdir -p "$download_cache"
tidb_archive="$download_cache/$tidb_dir.tar.gz"
if [[ ! -s "$tidb_archive" ]]; then
    temporary=$(mktemp "$tidb_archive.XXXXXX")
    if ! curl --fail --location --retry 3 --output "$temporary" "https://tiup-mirrors.pingcap.com/$tidb_dir.tar.gz"; then
        rm -f "$temporary"
        exit 1
    fi
    chmod 644 "$temporary"
    mv "$temporary" "$tidb_archive"
fi
if [[ ! -x "$tidb_dir/bin/tidb-server" ]]; then
    mkdir -p "$tidb_dir/bin"
    tar -xzf "$tidb_archive" -C "$tidb_dir/bin"
fi
${tidb_dir}/bin/tidb-server -store mocktikv -P 4111 > tidb.log 2>&1 &
sleep 5
tidb_pid=`pgrep -n tidb-server`

echo "build && run Java example program mysqldemo"
cd byteman-example/mysqldemo
mvn ${MAVEN_REPO_LOCAL:+"-Dmaven.repo.local=$MAVEN_REPO_LOCAL"} -X package -Dmaven.test.skip=true -Dmaven.wagon.http.ssl.insecure=true -Dmaven.wagon.http.ssl.allowall=true

export MYSQL_DSN=jdbc:"mysql://127.0.0.1:4111/test"                        
export MYSQL_USER=root                             
export MYSQL_CONNECTOR_VERSION=8
mvn ${MAVEN_REPO_LOCAL:+"-Dmaven.repo.local=$MAVEN_REPO_LOCAL"} exec:java -Dexec.mainClass="com.mysqldemo.App" > mysqldemo.log 2>&1 &
# make sure it works
for (( i=0; i<=20; i++ ))
do
    tail_log=`tail -1 mysqldemo.log`
    if [ "$tail_log" == "Server start!" ]; then
        break
    fi
    sleep 5
done
cd -

# TODO: get the PID more accurately
pid=`pgrep -n java`

echo "send request to mysqldemo, and can get result success"
curl -X GET "http://127.0.0.1:8001/query?sql=SELECT%20*%20FROM%20mysql.user" > user_info.log
check_contains "root" user_info.log

$bin_path/chaosd attack jvm mysql --database mysql --table user --port 9299 -v 8 --exception "BOOM" --pid $pid
sleep 1

echo "send request to mysqldemo, and will get a BOOM exception"
curl -X GET "http://127.0.0.1:8001/query?sql=SELECT%20*%20FROM%20mysql.user" > user_info.log
check_contains "BOOM" user_info.log

echo "clean"
kill $pid
kill $tidb_pid
