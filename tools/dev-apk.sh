#!/bin/bash
# Development helper, run on the build host: build the debug APK of the Android player.
set -e
cd /opt/screenherd-src/android
echo "sdk.dir=/opt/android-sdk" > local.properties
export GRADLE_USER_HOME=/opt/build-dl/gradle-home ANDROID_HOME=/opt/android-sdk
/opt/gradle/current/bin/gradle --no-daemon --console=plain -q :app:assembleDebug
ls -la app/build/outputs/apk/debug/*.apk
