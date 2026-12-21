plugins {
    id("com.android.application")
}

android {
    namespace = "org.screenherd.player"
    compileSdk = 36
    buildToolsVersion = "37.0.0"

    defaultConfig {
        applicationId = "org.screenherd.player"
        minSdk = 23
        targetSdk = 36
        versionCode = 4
        versionName = "0.3.2"
    }
    buildTypes {
        debug {
            // -PsideBySide builds a copy that installs next to the real player, for trying things on a screen in use.
            if (project.hasProperty("sideBySide")) applicationIdSuffix = ".test"
        }
        release {
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"))
        }
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildFeatures {
        buildConfig = true
    }
}

dependencies {
    val media3 = "1.11.1"
    implementation("androidx.media3:media3-exoplayer:$media3")
    implementation("androidx.media3:media3-exoplayer-rtsp:$media3")
    implementation("androidx.media3:media3-exoplayer-hls:$media3")
    implementation("androidx.media3:media3-ui:$media3")
}
