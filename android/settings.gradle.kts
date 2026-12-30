// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

pluginManagement {
    repositories {
        // scripts/deps.py fills this. The others are only used for updates.
        maven("../deps/maven") { metadataSources { gradleMetadata(); mavenPom() } }
        google { content { includeGroupByRegex("(androidx|com\\.android)(\\..*)?") } }
        mavenCentral()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        // scripts/deps.py fills this. The others are only used for updates.
        maven("../deps/maven") { metadataSources { gradleMetadata(); mavenPom() } }
        google { content { includeGroupByRegex("(androidx|com\\.android)(\\..*)?") } }
        mavenCentral()
    }
}

rootProject.name = "qroc"
include(":app")
