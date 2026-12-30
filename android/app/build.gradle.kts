// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

plugins {
    id("com.android.application")
}

fun git(vararg args: String) =
    providers.exec { commandLine("git", *args) }.standardOutput.asText.get().trim()

/**
 * Android refuses an update with a lower number than the installed app has. The
 * number consists of the latest tag and how many commits came after it, as in
 * 10203045 for 45 commits after v1.2.3.
 */
fun versionNumber(): Int {
    val version = git("describe", "--tags", "--match=v*", "--long", "--always")
    // Without a tag this is only the hash of the commit.
    if (!version.startsWith("v")) return minOf(git("rev-list", "--count", "HEAD").toInt(), 999)
    val parts = Regex("""v(\d{1,2})\.(\d{1,2})\.(\d{1,2})-(\d+)-g[0-9a-f]+""").matchEntire(version)
    val (major, minor, patch, commits) = parts?.groupValues?.drop(1)?.map(String::toInt)
        ?: throw GradleException("The tag in $version isn't like v1.2.3, with at most two digits each")
    return major * 10_000_000 + minor * 100_000 + patch * 1_000 + minOf(commits, 999)
}

android {
    namespace = "se.pxy.qroc"
    compileSdk = 37
    buildToolsVersion = "37.0.0"

    defaultConfig {
        applicationId = "se.pxy.qroc"
        // The app is for the latest stable Android and the one before it.
        minSdk = compileSdk!! - 1
        targetSdk = compileSdk
        versionCode = versionNumber()
        // Other tags than those of a version don't count.
        versionName = git("describe", "--tags", "--match=v*", "--always", "--dirty")
            .removePrefix("v")
        ndk { abiFilters += "arm64-v8a" }
    }

    buildTypes {
        release {
            // R8 leaves out the code and resources that the app doesn't use.
            isMinifyEnabled = true
            isShrinkResources = true
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro",
            )
        }
    }

    // Android only runs programs that were unpacked when the app was
    // installed, and it only unpacks files named like a native library.
    packaging { jniLibs { useLegacyPackaging = true } }
}

dependencies {
    constraints { implementation("com.google.guava:guava:33.8.0-android") }
    implementation("androidx.activity:activity:1.13.1")
    implementation("androidx.camera:camera-camera2:1.7.0")
    implementation("androidx.camera:camera-lifecycle:1.7.0")
    implementation("androidx.camera:camera-view:1.7.0")
    implementation("com.google.zxing:core:3.6.0")
    testImplementation("junit:junit:4.13.2")
}

// Every library in the app has to be covered by the list of licences.
val checkLicences = tasks.register("checkLicences") {
    val list = rootProject.file("LICENSE-libraries.txt")
    val groups = provider {
        listOf("debugRuntimeClasspath", "releaseRuntimeClasspath")
            .flatMap { configurations[it].incoming.resolutionResult.allComponents }
            .mapNotNull { (it.id as? ModuleComponentIdentifier)?.group }.toSortedSet()
    }
    doLast {
        val prefix = "Maven groups: "
        val listed = list.readLines().filter { it.startsWith(prefix) }
            .flatMap { it.removePrefix(prefix).split(", ") }
        val missing = groups.get().filterNot { group ->
            listed.any { it == group || it.endsWith(".*") && group.startsWith(it.dropLast(1)) }
        }
        check(missing.isEmpty()) { "${list.name} has nothing about $missing" }
    }
}
tasks.named("preBuild") { dependsOn(checkLicences) }
