plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.compose)
    alias(libs.plugins.kotlin.serialization)
}

android {
    namespace = "dev.agentmesh.android"
    compileSdk { version = release(37) { minorApiLevel = 2 } }

    defaultConfig {
        applicationId = "dev.agentmesh.android"
        minSdk = 26
        targetSdk = 36
        versionCode = 56
        versionName = "0.14.0"
        // What Settings' About says besides the version; empty where git can't say (a source archive).
        // The check passes -PnoCommit: a hash that changes with every commit would recompile all the Kotlin each time.
        val commit = if (providers.gradleProperty("noCommit").isPresent) "" else runCatching { providers.exec { commandLine("git", "rev-parse", "--short=12", "HEAD"); isIgnoreExitValue = true }.standardOutput.asText.get().trim() }.getOrDefault("")
        buildConfigField("String", "COMMIT", "\"$commit\"")
    }

    // The release key: a keystore kept off the repo (docs/releases.md, "The keys"), named by the environment. Without
    // AGENT_MESH_ANDROID_KEYSTORE the release APK is left unsigned (app-release-unsigned.apk), never signed with the debug
    // key: a debug-signed APK under the real application id could not be upgraded by a release-signed one.
    val releaseKeystore = providers.environmentVariable("AGENT_MESH_ANDROID_KEYSTORE").orNull?.takeIf { it.isNotBlank() }
    if (releaseKeystore != null) {
        fun env(name: String) = providers.environmentVariable(name).orNull?.takeIf { it.isNotBlank() }
        val storePw = env("AGENT_MESH_ANDROID_KEYSTORE_PASSWORD")
            ?: error("AGENT_MESH_ANDROID_KEYSTORE is set but AGENT_MESH_ANDROID_KEYSTORE_PASSWORD is empty or not set")
        check(file(releaseKeystore).isFile) { "AGENT_MESH_ANDROID_KEYSTORE: $releaseKeystore is not a file" }
        signingConfigs.create("release") {
            storeFile = file(releaseKeystore)
            storeType = "PKCS12"
            storePassword = storePw
            keyAlias = env("AGENT_MESH_ANDROID_KEY_ALIAS") ?: "agent-mesh"
            keyPassword = env("AGENT_MESH_ANDROID_KEY_PASSWORD") ?: storePw
        }
    }

    buildTypes {
        debug { applicationIdSuffix = ".debug" }
        // The APK that is released, and the one to judge speed by: not debuggable and optimized by R8 (Compose runs several
        // times faster than in the debug build). Not shrunk or renamed (proguard-rules.pro). Signed only with the release key.
        release {
            isMinifyEnabled = true
            isShrinkResources = false
            isDebuggable = false
            if (releaseKeystore != null) signingConfig = signingConfigs.getByName("release")
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
        }
    }
    buildFeatures { compose = true; buildConfig = true }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    sourceSets {
        // The pictures (SHOTS=1) are compiled alone: nothing keeps the old tests compiling.
        if (providers.environmentVariable("SHOTS").orElse("").get().isNotEmpty()) getByName("test") { kotlin.directories.clear(); java.directories.clear(); kotlin.directories.add("src/shots/kotlin") }
        // The generated protobuf and ConnectRPC code (scripts/gen.sh), committed like daemon/gen.
        getByName("main") {
            java.directories.add("src/gen/java")
            kotlin.directories.add("src/gen/kotlin")
            // The theme files both apps share (../shared/themes/*.json, read as assets/themes/*.json).
            assets.directories.add("../../shared")
        }
    }
    testOptions {
        unitTests {
            isIncludeAndroidResources = true
            isReturnDefaultValues = true
            // SKIP_E2E=1 skips the tests that build and run a real meshd; it must change the task's inputs, or a
            // cached run of the other kind would be reused.
            all { test ->
                test.inputs.property("skipE2e", providers.environmentVariable("SKIP_E2E").orElse(""))
                // With SHOTS=1 the test sources are the pictures' alone (sourceSets above).
                test.inputs.property("shots", providers.environmentVariable("SHOTS").orElse(""))
            }
        }
    }
    lint { abortOnError = true; warningsAsErrors = false }
}


dependencies {
    implementation(project(":terminal-emulator"))
    implementation(platform(libs.compose.bom))
    implementation(libs.compose.ui)
    implementation(libs.compose.ui.tooling.preview)
    implementation(libs.compose.foundation)
    implementation(libs.compose.material3)
    implementation(libs.compose.material.icons)
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.navigation.compose)
    implementation(libs.androidx.lifecycle.runtime.compose)
    implementation(libs.androidx.lifecycle.viewmodel.compose)
    implementation(libs.androidx.lifecycle.process)
    implementation(libs.coroutines.android)
    implementation(libs.serialization.json)
    implementation(libs.okhttp)
    implementation(libs.connect.kotlin)
    implementation(libs.connect.okhttp)
    implementation(libs.connect.javalite)
    implementation(libs.protobuf.javalite)
    implementation(libs.markdown.m3)
    // Syntax colours in the code blocks of a chat reply (Highlights, pure Kotlin, ~40 languages).
    implementation(libs.markdown.code)
    // The pairing screen's QR scanner: CameraX for the preview and frames, ZXing (pure Java, Apache-2.0) to decode them.
    implementation(libs.camerax.core)
    implementation(libs.camerax.camera2)
    implementation(libs.camerax.lifecycle)
    implementation(libs.camerax.view)
    implementation(libs.zxing.core)
    // UnifiedPush (docs/apps.md, "Push"): the distributor (ntfy) hands pushes to the app; the library decrypts them.
    implementation(libs.unifiedpush.connector)
    debugImplementation(libs.compose.ui.tooling)
    debugImplementation(libs.compose.ui.test.manifest)

    testImplementation(libs.junit)
    testImplementation(libs.coroutines.test)
    testImplementation(libs.okhttp.mockwebserver)
    testImplementation(libs.okhttp.tls)
    testImplementation(libs.robolectric)
    // The UnifiedPush library's own WebPush decryptor, in DaemonE2ETest: meshd's encryption against what the phone runs.
    testImplementation(libs.tink.android)
    testImplementation(platform(libs.compose.bom))
    testImplementation(libs.compose.ui.test.junit4)
}

// The UnifiedPush connector depends on Google Tink's JVM artifact, which brings protobuf-java beside this app's
// protobuf-javalite; its docs ask an Android app to use tink-android (the same API, built for Android) instead.
configurations.configureEach {
    resolutionStrategy.dependencySubstitution {
        substitute(module("com.google.crypto.tink:tink")).using(module("com.google.crypto.tink:tink-android:${libs.versions.tink.get()}"))
    }
}
