// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import android.app.Activity
import android.os.Bundle
import android.view.View
import android.widget.TextView

/** Shows the file that scripts/licences.py has made. */
class LicencesActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.licences)
        findViewById<View>(R.id.navigation).setOnClickListener { finish() }
        findViewById<TextView>(R.id.licences).text =
            assets.open("licences.txt").bufferedReader().use { it.readText() }
    }
}
